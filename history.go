package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/codecommit"
	"github.com/aws/aws-sdk-go-v2/service/codecommit/types"
)

// Hai nguồn cho panel: nhánh mới được thêm, và các commit mới nhất.

const (
	branchesAction = "codecommit.branches"
	commitsAction  = "codecommit.commits"

	// Repo nhiều nhánh hơn thì không theo dõi được nhánh mới.
	maxTracked = 5000
	// Nhánh mới trả về: thấy lần đầu trong chừng này ngày, và không quá chừng này nhánh.
	newDays        = 30
	maxNewBranches = 30
	// Nhiều nhánh hơn thì chỉ xem commit của nhánh chính: mỗi nhánh tốn một lời gọi.
	maxHeads = 30
	// Số commit trả về cho một repo.
	maxCommits = 10
	// Giới hạn của BatchGetCommits.
	maxBatch = 100
)

// branchState là sổ các nhánh đã thấy. OpsDeck giữ hộ và gửi lại nguyên vẹn ở lần gọi sau.
type branchState struct {
	// Lúc bắt đầu theo dõi, giây từ 1970.
	Since int64 `json:"since"`
	// Tên nhánh và lúc thấy lần đầu; 0 là đã có sẵn khi bắt đầu theo dõi.
	Seen map[string]int64 `json:"seen"`
}

func readState(stdin io.Reader) (*branchState, error) {
	data, err := io.ReadAll(stdin)
	if err != nil {
		return nil, err
	}
	var input struct {
		State *string `json:"state"`
	}
	if len(data) > 0 {
		if err := json.Unmarshal(data, &input); err != nil {
			return nil, badRequest("Dữ liệu OpsDeck gửi vào không đúng dạng.")
		}
	}
	if input.State == nil {
		return nil, &Error{Code: "old_opsdeck", Message: "Cần OpsDeck bản mới hơn để theo dõi nhánh mới."}
	}
	if *input.State == "" {
		return nil, nil
	}
	var s branchState
	if err := json.Unmarshal([]byte(*input.State), &s); err != nil || s.Seen == nil || s.Since == 0 {
		// Coi như lần đầu thì nhánh mới sẽ bị bỏ sót mà không ai biết.
		return nil, &Error{Code: "bad_state", Message: "Sổ các nhánh đã thấy bị hỏng. Xóa file của nó trong thư mục panel-state của OpsDeck để theo dõi lại từ đầu."}
	}
	return &s, nil
}

// listBranches trả tên mọi nhánh. complete là false khi repo nhiều nhánh hơn mức đọc.
func listBranches(ctx context.Context, api codeCommitAPI, repo string, limit int) (names []string, complete bool, err error) {
	in := &codecommit.ListBranchesInput{RepositoryName: &repo}
	for {
		out, err := api.ListBranches(ctx, in)
		if err != nil {
			return nil, false, err
		}
		names = append(names, out.Branches...)
		if len(names) > limit {
			return names[:limit], false, nil
		}
		if aws.ToString(out.NextToken) == "" {
			return names, true, nil
		}
		in.NextToken = out.NextToken
	}
}

// branchHeads trả commit mới nhất của từng nhánh, vài nhánh một lúc. Nhánh vừa bị xóa thì bỏ qua.
func branchHeads(ctx context.Context, api codeCommitAPI, repo string, names []string) (map[string]string, error) {
	heads, errs := make([]string, len(names)), make([]error, len(names))
	var wg sync.WaitGroup
	slots := make(chan struct{}, 5)
	for i, name := range names {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer func() { <-slots; wg.Done() }()
			out, err := api.GetBranch(ctx, &codecommit.GetBranchInput{RepositoryName: &repo, BranchName: &name})
			var gone *types.BranchDoesNotExistException
			if errors.As(err, &gone) {
				return
			}
			if errs[i] = err; err == nil {
				heads[i] = aws.ToString(out.Branch.CommitId)
			}
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	found := map[string]string{}
	for i, name := range names {
		if heads[i] != "" {
			found[name] = heads[i]
		}
	}
	return found, nil
}

// getCommits đọc commit theo lô và thêm vào into. Commit không tìm thấy thì không có trong đó.
func getCommits(ctx context.Context, api codeCommitAPI, repo string, ids []string, into map[string]types.Commit) error {
	for batch := range slices.Chunk(ids, maxBatch) {
		out, err := api.BatchGetCommits(ctx, &codecommit.BatchGetCommitsInput{RepositoryName: &repo, CommitIds: batch})
		if err != nil {
			return err
		}
		for _, c := range out.Commits {
			into[aws.ToString(c.CommitId)] = c
		}
	}
	return nil
}

func committedAt(c types.Commit) int64 {
	if c.Committer == nil {
		return 0
	}
	return gitSeconds(aws.ToString(c.Committer.Date))
}

func subject(c types.Commit) string {
	line, _, _ := strings.Cut(aws.ToString(c.Message), "\n")
	return line
}

func writer(c types.Commit) string {
	if c.Author == nil {
		return ""
	}
	return aws.ToString(c.Author.Name)
}

// showCommit để bấm vào bản ghi thì mở các file mà commit đó đã đổi.
func showCommit(r *Record, id string) {
	r.Action, r.Params = "codecommit.changes", map[string]string{"commit": id}
}

// newBranches là các nhánh xuất hiện từ lần đọc trước. CodeCommit không cho biết ngày tạo nhánh, nên chỉ
// nói được lúc thấy lần đầu. Lần đọc đầu tiên chỉ ghi sổ, không coi nhánh nào là mới.
func newBranches(ctx context.Context, api codeCommitAPI, region, repo string, stdin io.Reader, now time.Time) (*View, error) {
	state, err := readState(stdin)
	if err != nil {
		return nil, err
	}
	names, complete, err := listBranches(ctx, api, repo, maxTracked)
	if err != nil {
		return nil, err
	}
	view := &View{Kind: "records", Records: []Record{}}
	if !complete {
		// AWS không hứa thứ tự của danh sách, nên tên lạ trong một danh sách bị cắt chưa chắc là nhánh mới.
		view.Note = "Repository có hơn 5.000 nhánh nên không theo dõi được nhánh mới."
		return view, nil
	}
	next := branchState{Since: now.Unix(), Seen: make(map[string]int64, len(names))}
	if state != nil {
		next.Since = state.Since
	}
	var fresh []string
	for _, name := range names {
		if state != nil {
			at, known := state.Seen[name]
			if !known {
				at = now.Unix()
			}
			next.Seen[name] = at
			if at > now.AddDate(0, 0, -newDays).Unix() {
				fresh = append(fresh, name)
			}
		} else {
			next.Seen[name] = 0
		}
	}
	slices.SortFunc(fresh, func(a, b string) int {
		if d := next.Seen[b] - next.Seen[a]; d != 0 {
			return int(d)
		}
		return strings.Compare(a, b)
	})
	if len(fresh) > maxNewBranches {
		fresh, view.More = fresh[:maxNewBranches], true
	}
	heads, err := branchHeads(ctx, api, repo, fresh)
	if err != nil {
		return nil, err
	}
	commits := map[string]types.Commit{}
	if err := getCommits(ctx, api, repo, distinct(heads), commits); err != nil {
		return nil, err
	}
	for _, name := range fresh {
		id, ok := heads[name]
		if !ok {
			continue
		}
		c := commits[id]
		r := Record{
			ID: id, Title: name, Branch: name, Repo: repo, At: next.Seen[name],
			By: writer(c), Note: subject(c), CommitAt: committedAt(c),
			// Hai nhánh mới có thể cùng một commit, nên link phải là của nhánh.
			URL: consoleURL(region, repo, "browse/refs/heads/"+url.PathEscape(name)),
		}
		showCommit(&r, id)
		view.Records = append(view.Records, r)
	}
	saved, err := json.Marshal(next)
	if err != nil {
		return nil, err
	}
	view.State, view.Since = string(saved), next.Since
	return view, nil
}

func distinct(heads map[string]string) []string {
	var ids []string
	for _, id := range heads {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// latestCommits là các commit mới nhất của repo, mới nhất trước: của mọi nhánh, hoặc chỉ của ref. CodeCommit không
// có lệnh xem lịch sử, nên đi ngược từ commit cuối của các nhánh.
func latestCommits(ctx context.Context, api codeCommitAPI, region, repo, ref string) (*View, error) {
	view := &View{Kind: "records", Records: []Record{}}
	main, names := ref, []string{ref}
	if ref == "" {
		info, err := api.GetRepository(ctx, &codecommit.GetRepositoryInput{RepositoryName: &repo})
		if err != nil {
			return nil, err
		}
		if main = aws.ToString(info.RepositoryMetadata.DefaultBranch); main == "" {
			return view, nil
		}
		all, complete, err := listBranches(ctx, api, repo, maxHeads)
		if err != nil {
			return nil, err
		}
		if names = all; !complete {
			names = []string{main}
			view.Note = "Repository có hơn 30 nhánh nên chỉ xem commit của nhánh chính. Muốn xem nhánh khác thì khai thêm mục có nhánh đó."
		}
	}
	heads, err := branchHeads(ctx, api, repo, names)
	if err != nil {
		return nil, err
	}
	if ref != "" && len(heads) == 0 {
		return nil, &Error{Code: "not_found", Message: "Không còn nhánh này trong repository."}
	}
	commits := map[string]types.Commit{}
	branch := map[string]string{}
	for name, id := range heads {
		if old, taken := branch[id]; !taken || name == main || (old != main && name < old) {
			branch[id] = name
		}
	}
	top := func() []string {
		ids := make([]string, 0, len(commits))
		for id := range commits {
			ids = append(ids, id)
		}
		slices.SortFunc(ids, func(a, b string) int {
			if d := committedAt(commits[b]) - committedAt(commits[a]); d != 0 {
				return int(d)
			}
			return strings.Compare(a, b)
		})
		return ids[:min(len(ids), maxCommits)]
	}
	asked := map[string]bool{}
	// Mỗi vòng thêm cha của những commit đang đứng đầu; đủ cha rồi thì chúng đúng là mới nhất.
	for want := distinct(heads); len(want) > 0; {
		for _, id := range want {
			asked[id] = true
		}
		if err := getCommits(ctx, api, repo, want, commits); err != nil {
			return nil, err
		}
		want = nil
		for _, id := range top() {
			for _, parent := range commits[id].Parents {
				if _, taken := branch[parent]; !taken {
					branch[parent] = branch[id]
				}
				if !asked[parent] && !slices.Contains(want, parent) {
					want = append(want, parent)
				}
			}
		}
	}
	// Commit đã nằm trong nhánh chính thì ghi nhánh chính, dù gặp nó từ nhánh khác trước.
	for walk := []string{heads[main]}; len(walk) > 0; {
		id := walk[0]
		walk = walk[1:]
		c, ok := commits[id]
		if !ok || asked["main "+id] {
			continue
		}
		asked["main "+id] = true
		branch[id] = main
		walk = append(walk, c.Parents...)
	}
	for _, id := range top() {
		c := commits[id]
		r := Record{
			ID: id, Title: subject(c), Branch: branch[id], Repo: repo, By: writer(c), At: committedAt(c),
			URL: consoleURL(region, repo, "commit/"+url.PathEscape(id)),
		}
		showCommit(&r, id)
		view.Records = append(view.Records, r)
	}
	return view, nil
}
