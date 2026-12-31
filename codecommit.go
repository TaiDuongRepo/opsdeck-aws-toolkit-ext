package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/codecommit"
	"github.com/aws/aws-sdk-go-v2/service/codecommit/types"
	"github.com/pmezard/go-difflib/difflib"
)

const (
	maxPRs   = 30
	maxFiles = 900
)

type codeCommitAPI interface {
	GetRepository(context.Context, *codecommit.GetRepositoryInput, ...func(*codecommit.Options)) (*codecommit.GetRepositoryOutput, error)
	GetBranch(context.Context, *codecommit.GetBranchInput, ...func(*codecommit.Options)) (*codecommit.GetBranchOutput, error)
	GetCommit(context.Context, *codecommit.GetCommitInput, ...func(*codecommit.Options)) (*codecommit.GetCommitOutput, error)
	GetDifferences(context.Context, *codecommit.GetDifferencesInput, ...func(*codecommit.Options)) (*codecommit.GetDifferencesOutput, error)
	ListPullRequests(context.Context, *codecommit.ListPullRequestsInput, ...func(*codecommit.Options)) (*codecommit.ListPullRequestsOutput, error)
	GetPullRequest(context.Context, *codecommit.GetPullRequestInput, ...func(*codecommit.Options)) (*codecommit.GetPullRequestOutput, error)
	GetMergeConflicts(context.Context, *codecommit.GetMergeConflictsInput, ...func(*codecommit.Options)) (*codecommit.GetMergeConflictsOutput, error)
	GetBlob(context.Context, *codecommit.GetBlobInput, ...func(*codecommit.Options)) (*codecommit.GetBlobOutput, error)
	ListRepositories(context.Context, *codecommit.ListRepositoriesInput, ...func(*codecommit.Options)) (*codecommit.ListRepositoriesOutput, error)
	BatchGetCommits(context.Context, *codecommit.BatchGetCommitsInput, ...func(*codecommit.Options)) (*codecommit.BatchGetCommitsOutput, error)
	ListBranches(context.Context, *codecommit.ListBranchesInput, ...func(*codecommit.Options)) (*codecommit.ListBranchesOutput, error)
}

// parseRepo tách codecommit://repo?ref=nhánh. ref rỗng là nhánh mặc định.
func parseRepo(path string) (repo, ref string, ok bool) {
	rest, ok := strings.CutPrefix(path, "codecommit://")
	rest, query, hasQuery := strings.Cut(rest, "?")
	repo = strings.Trim(rest, "/")
	if !ok || repo == "" || strings.Contains(repo, "/") {
		return "", "", false
	}
	if hasQuery {
		value, found := strings.CutPrefix(query, "ref=")
		// PathUnescape đọc được cả dạng mã hóa hết (%2F, %C3...), và giữ nguyên "+".
		decoded, err := url.PathUnescape(value)
		if !found || err != nil || decoded == "" {
			return "", "", false
		}
		ref = decoded
	}
	return repo, ref, true
}

// Chỉ mã hóa ký tự làm đọc lại bị hiểu nhầm, còn lại để nguyên cho người dùng đọc được.
var refEscaper = strings.NewReplacer("%", "%25", "&", "%26", "#", "%23", "+", "%2B")

func repoPath(repo, ref string) string {
	return "codecommit://" + repo + "?ref=" + refEscaper.Replace(ref)
}

func openCodeCommit(ctx context.Context, api codeCommitAPI, repo, ref string, req Request) (*View, error) {
	switch req.Action {
	case "codecommit.status":
		return repoStatus(ctx, api, repo, ref)
	case "codecommit.changes":
		if id := req.Params["commit"]; id != "" {
			return commitChanges(ctx, api, repo, id, "")
		}
		return changes(ctx, api, repo, ref)
	case "codecommit.prs":
		return pullRequests(ctx, api, repo, ref)
	case "codecommit.pr":
		return pullRequest(ctx, api, repo, req.Params["id"])
	case "codecommit.diff":
		return fileDiff(ctx, api, repo, req.Params)
	}
	return nil, badRequest("Không có action " + req.Action + ".")
}

// changes là các file commit mới nhất của nhánh (ref, không có thì nhánh mặc định) đã đổi so với commit trước nó.
func changes(ctx context.Context, api codeCommitAPI, repo, ref string) (*View, error) {
	branch := ref
	if branch == "" {
		info, err := api.GetRepository(ctx, &codecommit.GetRepositoryInput{RepositoryName: &repo})
		if err != nil {
			return nil, err
		}
		branch = aws.ToString(info.RepositoryMetadata.DefaultBranch)
		if branch == "" {
			return textView(repo, "Repository chưa có commit nào."), nil
		}
	}
	b, err := api.GetBranch(ctx, &codecommit.GetBranchInput{RepositoryName: &repo, BranchName: &branch})
	if err != nil {
		return nil, err
	}
	return commitChanges(ctx, api, repo, aws.ToString(b.Branch.CommitId), branch)
}

// commitChanges là các file một commit đã đổi so với commit trước nó. branch chỉ để ghi trong tên, có thể rỗng.
func commitChanges(ctx context.Context, api codeCommitAPI, repo, id, branch string) (*View, error) {
	c, err := api.GetCommit(ctx, &codecommit.GetCommitInput{RepositoryName: &repo, CommitId: &id})
	if err != nil {
		return nil, err
	}
	before := ""
	if len(c.Commit.Parents) > 0 {
		before = c.Commit.Parents[0]
	}
	rows, err := differences(ctx, api, repo, before, id)
	if err != nil {
		return nil, err
	}
	author := ""
	if c.Commit.Author != nil {
		author = aws.ToString(c.Commit.Author.Name)
	}
	subject, _, _ := strings.Cut(aws.ToString(c.Commit.Message), "\n")
	if branch != "" {
		branch = "@" + branch
	}
	title := fmt.Sprintf("%s%s · %.8s · %s · %s", repo, branch, id, author, subject)
	return table(title, []string{"Đổi", "File"}, rows), nil
}

// differences trả mỗi file đổi thành một dòng mở được diff.
func differences(ctx context.Context, api codeCommitAPI, repo, before, after string) ([]Row, error) {
	in := &codecommit.GetDifferencesInput{RepositoryName: &repo, AfterCommitSpecifier: &after}
	if before != "" {
		in.BeforeCommitSpecifier = &before
	}
	var rows []Row
	for {
		out, err := api.GetDifferences(ctx, in)
		if err != nil {
			return nil, err
		}
		for _, d := range out.Differences {
			path, params := "", map[string]string{}
			if d.BeforeBlob != nil {
				path = aws.ToString(d.BeforeBlob.Path)
				params["before"] = aws.ToString(d.BeforeBlob.BlobId)
			}
			if d.AfterBlob != nil {
				path = aws.ToString(d.AfterBlob.Path)
				params["after"] = aws.ToString(d.AfterBlob.BlobId)
			}
			params["path"] = path
			kind := map[types.ChangeTypeEnum]string{types.ChangeTypeEnumAdded: "Thêm", types.ChangeTypeEnumDeleted: "Xóa", types.ChangeTypeEnumModified: "Sửa"}[d.ChangeType]
			rows = append(rows, Row{Cells: []string{kind, path}, Action: "codecommit.diff", Params: params})
			if len(rows) == maxFiles {
				return append(rows, Row{Cells: []string{"", "Còn nữa, chỉ hiện 900 file đầu."}}), nil
			}
		}
		if out.NextToken == nil {
			return rows, nil
		}
		in.NextToken = out.NextToken
	}
}

// pullRequests liệt kê PR đang mở, mới nhất trước. Có ref thì chỉ PR gộp vào nhánh đó.
func pullRequests(ctx context.Context, api codeCommitAPI, repo, ref string) (*View, error) {
	var prs []*types.PullRequest
	more := false
	if ref != "" {
		var err error
		if prs, more, err = pullRequestsInto(ctx, api, repo, ref); err != nil {
			return nil, err
		}
	} else {
		out, err := api.ListPullRequests(ctx, &codecommit.ListPullRequestsInput{
			RepositoryName:    &repo,
			PullRequestStatus: types.PullRequestStatusEnumOpen,
			MaxResults:        aws.Int32(maxPRs),
		})
		if err != nil {
			return nil, err
		}
		if prs, err = getPullRequests(ctx, api, out.PullRequestIds); err != nil {
			return nil, err
		}
		more = out.NextToken != nil
	}
	slices.SortFunc(prs, func(a, b *types.PullRequest) int {
		return aws.ToTime(b.LastActivityDate).Compare(aws.ToTime(a.LastActivityDate))
	})
	note := "Còn PR khác, chỉ hiện 30 PR đầu."
	if ref != "" && more {
		note = "Mới lọc trong 100 PR đầu, có thể còn PR khác."
	}
	if len(prs) > maxPRs {
		prs, more = prs[:maxPRs], true
	}
	var rows []Row
	for _, pr := range prs {
		id := aws.ToString(pr.PullRequestId)
		rows = append(rows, Row{
			Cells:  []string{id, aws.ToString(pr.Title), author(pr), branches(pr, repo)},
			Action: "codecommit.pr",
			Params: map[string]string{"id": id},
		})
	}
	if more {
		rows = append(rows, Row{Cells: []string{"", note, "", ""}})
	}
	title := "PR đang mở của " + repo
	if ref != "" {
		title += " vào " + ref
	}
	return table(title, []string{"#", "Tiêu đề", "Người tạo", "Nhánh"}, rows), nil
}

// getPullRequests lấy chi tiết từng PR, vài cái một lúc.
func getPullRequests(ctx context.Context, api codeCommitAPI, ids []string) ([]*types.PullRequest, error) {
	prs, errs := make([]*types.PullRequest, len(ids)), make([]error, len(ids))
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for i, id := range ids {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer func() { <-slots; wg.Done() }()
			got, err := api.GetPullRequest(ctx, &codecommit.GetPullRequestInput{PullRequestId: &id})
			if errs[i] = err; err == nil {
				prs[i] = got.PullRequest
			}
		}()
	}
	wg.Wait()
	return prs, errors.Join(errs...)
}

// pullRequestsInto lọc PR đang mở theo nhánh đích. CodeCommit không lọc hộ được.
func pullRequestsInto(ctx context.Context, api codeCommitAPI, repo, branch string) ([]*types.PullRequest, bool, error) {
	ids, more, err := openPullRequests(ctx, api, repo)
	if err != nil {
		return nil, false, err
	}
	if len(ids) > maxCounted {
		ids, more = ids[:maxCounted], true
	}
	all, err := getPullRequests(ctx, api, ids)
	if err != nil {
		return nil, false, err
	}
	into := all[:0]
	for _, pr := range all {
		if t := target(pr, repo); t != nil && strings.TrimPrefix(aws.ToString(t.DestinationReference), "refs/heads/") == branch {
			into = append(into, pr)
		}
	}
	return into, more, nil
}

// author là phần cuối của ARN người tạo.
func author(pr *types.PullRequest) string {
	arn := aws.ToString(pr.AuthorArn)
	return arn[strings.LastIndex(arn, "/")+1:]
}

func target(pr *types.PullRequest, repo string) *types.PullRequestTarget {
	for i := range pr.PullRequestTargets {
		if aws.ToString(pr.PullRequestTargets[i].RepositoryName) == repo {
			return &pr.PullRequestTargets[i]
		}
	}
	return nil
}

func branches(pr *types.PullRequest, repo string) string {
	t := target(pr, repo)
	if t == nil {
		return ""
	}
	short := func(ref *string) string { return strings.TrimPrefix(aws.ToString(ref), "refs/heads/") }
	return short(t.SourceReference) + " → " + short(t.DestinationReference)
}

func pullRequest(ctx context.Context, api codeCommitAPI, repo, id string) (*View, error) {
	if id == "" {
		return nil, badRequest("Thiếu id của PR.")
	}
	out, err := api.GetPullRequest(ctx, &codecommit.GetPullRequestInput{PullRequestId: &id})
	if err != nil {
		return nil, err
	}
	pr := out.PullRequest
	t := target(pr, repo)
	if t == nil {
		return nil, badRequest("PR này không thuộc repository " + repo + ".")
	}
	rows := []Row{
		{Cells: []string{"Trạng thái", string(pr.PullRequestStatus)}},
		{Cells: []string{"Người tạo", author(pr)}},
		{Cells: []string{"Nhánh", branches(pr, repo)}},
	}
	if d := aws.ToString(pr.Description); d != "" {
		rows = append(rows, Row{Cells: []string{"Mô tả", d}})
	}
	// So từ merge base để chỉ thấy thay đổi của PR.
	before := aws.ToString(t.MergeBase)
	if before == "" {
		before = aws.ToString(t.DestinationCommit)
	}
	files, err := differences(ctx, api, repo, before, aws.ToString(t.SourceCommit))
	if err != nil {
		return nil, err
	}
	return table(fmt.Sprintf("PR #%s · %s", id, aws.ToString(pr.Title)), []string{"Mục", "Nội dung"}, append(rows, files...)), nil
}

// blob trả nội dung một phiên bản file; id rỗng là file chưa có hoặc đã xóa.
func blob(ctx context.Context, api codeCommitAPI, repo, id string) ([]byte, error) {
	if id == "" {
		return nil, nil
	}
	out, err := api.GetBlob(ctx, &codecommit.GetBlobInput{RepositoryName: &repo, BlobId: &id})
	if err != nil {
		return nil, err
	}
	return out.Content, nil
}

func fileDiff(ctx context.Context, api codeCommitAPI, repo string, params map[string]string) (*View, error) {
	if params["before"] == "" && params["after"] == "" {
		return nil, badRequest("Thiếu phiên bản file cần so.")
	}
	before, err := blob(ctx, api, repo, params["before"])
	if err != nil {
		return nil, err
	}
	after, err := blob(ctx, api, repo, params["after"])
	if err != nil {
		return nil, err
	}
	path := params["path"]
	if len(before) > maxPreview || len(after) > maxPreview || !isText(before) || !isText(after) {
		return textView(path, "File nhị phân hoặc lớn hơn 256 KB, không so được ở đây."), nil
	}
	text, err := difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
		A: lines(before), B: lines(after),
		FromFile: "a/" + path, ToFile: "b/" + path, Context: 3,
	})
	if err != nil {
		return nil, err
	}
	return &View{Kind: "diff", Title: path, Text: text}, nil
}

// lines tách giữ dấu xuống dòng. difflib.SplitLines thêm một dòng trống thừa ở cuối.
func lines(data []byte) []string {
	out := strings.SplitAfter(string(data), "\n")
	if last := len(out) - 1; out[last] == "" {
		return out[:last]
	} else {
		out[last] += "\n"
	}
	return out
}
