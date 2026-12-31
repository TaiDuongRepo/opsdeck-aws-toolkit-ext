package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/codecommit"
	"github.com/aws/aws-sdk-go-v2/service/codecommit/types"
	"github.com/aws/smithy-go"
)

// historyCC là một repo có thật nhánh và lịch sử. Tên nhánh trả về mỗi trang hai cái.
type historyCC struct {
	fakeCC
	heads   map[string]string
	parents map[string][]string
	times   map[string]int64
	gone    string
	err     error
	asked   *atomic.Int64
}

func (h historyCC) ListBranches(_ context.Context, in *codecommit.ListBranchesInput, _ ...func(*codecommit.Options)) (*codecommit.ListBranchesOutput, error) {
	var names []string
	for name := range h.heads {
		names = append(names, name)
	}
	slices.Sort(names)
	at := 0
	if in.NextToken != nil {
		fmt.Sscan(*in.NextToken, &at)
	}
	end := min(at+2, len(names))
	out := &codecommit.ListBranchesOutput{Branches: names[at:end]}
	if end < len(names) {
		out.NextToken = aws.String(fmt.Sprint(end))
	}
	return out, h.err
}

func (h historyCC) GetBranch(_ context.Context, in *codecommit.GetBranchInput, _ ...func(*codecommit.Options)) (*codecommit.GetBranchOutput, error) {
	h.asked.Add(1)
	id, ok := h.heads[*in.BranchName]
	if !ok || *in.BranchName == h.gone {
		return nil, &types.BranchDoesNotExistException{}
	}
	return &codecommit.GetBranchOutput{Branch: &types.BranchInfo{CommitId: &id}}, nil
}

func (h historyCC) BatchGetCommits(_ context.Context, in *codecommit.BatchGetCommitsInput, _ ...func(*codecommit.Options)) (*codecommit.BatchGetCommitsOutput, error) {
	if len(in.CommitIds) == 0 || len(in.CommitIds) > 100 {
		return nil, fmt.Errorf("%d commit một lần", len(in.CommitIds))
	}
	out := &codecommit.BatchGetCommitsOutput{}
	for _, id := range in.CommitIds {
		date := fmt.Sprintf("%d +0700", h.times[id])
		out.Commits = append(out.Commits, types.Commit{
			CommitId: &id, Message: aws.String("Việc " + id + "\n\nchi tiết"), Parents: h.parents[id],
			Author: &types.UserInfo{Name: aws.String("An")}, Committer: &types.UserInfo{Name: aws.String("Máy chủ"), Date: &date},
		})
	}
	return out, nil
}

func history() historyCC {
	return historyCC{
		heads:   map[string]string{"main": "m3", "feature/a b": "f1", "cu": "m1"},
		parents: map[string][]string{"m3": {"m2", "f0"}, "m2": {"m1"}, "f1": {"m2"}, "f0": {"m1"}},
		times:   map[string]int64{"m1": 100, "m2": 200, "f0": 250, "m3": 300, "f1": 400},
		asked:   &atomic.Int64{},
	}
}

func withInput(t *testing.T, api codeCommitAPI, action, path, input string) Response {
	t.Helper()
	awsFiles(t)
	arg := fmt.Sprintf(`{"protocol":1,"action":%q,"setting":{"profile":"demo"},"item":{"name":"x","path":%q}}`, action, path)
	view, err := run(t.Context(), arg, strings.NewReader(input), func(context.Context, string, string) (clients, error) {
		return clients{cc: api, region: "ap-southeast-1"}, nil
	})
	return respond(view, err, arg)
}

func sendState(state string) string {
	data, _ := json.Marshal(map[string]string{"state": state})
	return string(data)
}

func TestNewBranches(t *testing.T) {
	api := history()
	first := withInput(t, api, branchesAction, "codecommit://api", sendState(""))
	if !first.OK || len(first.View.Records) != 0 || first.View.State == "" || first.View.Since == 0 || first.View.Note != "" {
		t.Fatalf("lần đầu không nhánh nào là mới: %+v %+v", first.View, first.Error)
	}
	if api.asked.Load() != 0 {
		t.Error("lần đầu không cần hỏi từng nhánh")
	}
	// Hai nhánh mới cùng một commit, một nhánh bị xóa.
	api.heads["fix/x#1"], api.heads["fix/y"] = "m3", "m3"
	delete(api.heads, "cu")
	second := withInput(t, api, branchesAction, "codecommit://api?ref=main", sendState(first.View.State))
	if !second.OK || len(second.View.Records) != 2 || api.asked.Load() != 2 {
		t.Fatalf("%+v %+v, hỏi %d nhánh", second.View, second.Error, api.asked.Load())
	}
	r := second.View.Records[0]
	if r.Title != "fix/x#1" || r.Branch != "fix/x#1" || r.Repo != "api" || r.By != "An" || r.Note != "Việc m3" || r.CommitAt != 300 || r.At < first.View.Since {
		t.Errorf("%+v", r)
	}
	if !strings.Contains(r.URL, "/browse/refs/heads/fix%2Fx%231?") || r.URL == second.View.Records[1].URL {
		t.Errorf("link phải là của từng nhánh: %s", r.URL)
	}
	if r.Action != "codecommit.changes" || r.Params["commit"] != "m3" {
		t.Errorf("%+v", r)
	}
	if second.View.Since != first.View.Since || strings.Contains(second.View.State, `"cu"`) {
		t.Errorf("%s", second.View.State)
	}
	// Lần sau vẫn còn, giờ thấy không đổi. Nhánh vừa bị xóa giữa chừng thì bỏ qua.
	api.gone = "fix/y"
	third := withInput(t, api, branchesAction, "codecommit://api", sendState(second.View.State))
	if !third.OK || len(third.View.Records) != 1 || third.View.Records[0].At != r.At {
		t.Errorf("%+v %+v", third.View, third.Error)
	}
	// Thấy đã lâu thì thôi hiện.
	old := withInput(t, api, branchesAction, "codecommit://api", sendState(`{"since":5,"seen":{"main":0,"feature/a b":0,"fix/x#1":9,"fix/y":9}}`))
	if !old.OK || len(old.View.Records) != 0 || old.View.Since != 5 {
		t.Errorf("%+v %+v", old.View, old.Error)
	}
}

func TestNewBranchesState(t *testing.T) {
	for input, code := range map[string]string{"": "old_opsdeck", "{}": "old_opsdeck", sendState("{"): "bad_state", sendState("{}"): "bad_state"} {
		if got := withInput(t, history(), branchesAction, "codecommit://api", input); got.OK || got.Error.Code != code {
			t.Errorf("%q: muốn %s, có %+v", input, code, got)
		}
	}
}

func TestTooManyBranches(t *testing.T) {
	api := history()
	for i := range maxTracked {
		api.heads[fmt.Sprintf("nhanh/%04d", i)] = "m1"
	}
	got := withInput(t, api, branchesAction, "codecommit://api", sendState(`{"since":5,"seen":{"main":0}}`))
	if !got.OK || len(got.View.Records) != 0 || got.View.State != "" || got.View.Note == "" || api.asked.Load() != 0 {
		t.Errorf("danh sách bị cắt thì không được nói nhánh nào mới: %+v %+v", got.View, got.Error)
	}
	// Commit thì chỉ xem nhánh chính, và nói ra.
	got = withInput(t, api, commitsAction, "codecommit://api", "")
	if !got.OK || len(got.View.Records) != 4 || !strings.Contains(got.View.Note, "nhánh chính") || api.asked.Load() != 1 {
		t.Errorf("%+v %+v, hỏi %d nhánh", got.View, got.Error, api.asked.Load())
	}
	// Nhiều nhánh mới cùng lúc: cắt bớt và nói còn nữa.
	api = history()
	for i := range maxNewBranches + 5 {
		api.heads[fmt.Sprintf("nhanh/%04d", i)] = "m1"
	}
	got = withInput(t, api, branchesAction, "codecommit://api", sendState(`{"since":5,"seen":{"main":0,"cu":0,"feature/a b":0}}`))
	if !got.OK || len(got.View.Records) != maxNewBranches || !got.View.More {
		t.Errorf("%+v %+v", got.View, got.Error)
	}
}

func TestLatestCommits(t *testing.T) {
	got := withInput(t, history(), commitsAction, "codecommit://api", "")
	if !got.OK || got.View.Note != "" {
		t.Fatalf("%+v %+v", got.View, got.Error)
	}
	var all []string
	for _, r := range got.View.Records {
		all = append(all, r.ID+"@"+r.Branch)
	}
	// f0 và m2 gặp từ hai nhánh nhưng đã nằm trong main.
	if want := "f1@feature/a b m3@main f0@main m2@main m1@main"; strings.Join(all, " ") != want {
		t.Errorf("muốn %s, có %v", want, all)
	}
	r := got.View.Records[1]
	if r.Title != "Việc m3" || r.By != "An" || r.At != 300 || r.Repo != "api" || !strings.Contains(r.URL, "/commit/m3?") || r.Params["commit"] != "m3" {
		t.Errorf("%+v", r)
	}
	got = withInput(t, history(), commitsAction, "codecommit://api?ref=cu", "")
	if !got.OK || len(got.View.Records) != 1 || got.View.Records[0].Branch != "cu" {
		t.Errorf("chỉ nhánh đã khai: %+v %+v", got.View, got.Error)
	}
	if got = withInput(t, history(), commitsAction, "codecommit://api?ref=mat", ""); got.OK || got.Error.Code != "not_found" {
		t.Errorf("%+v", got)
	}
	// Lịch sử dài: đủ số dòng, không đi hết.
	api := history()
	for i := range 500 {
		id := fmt.Sprintf("d%d", i)
		api.times[id], api.parents[id] = int64(1000-i), []string{fmt.Sprintf("d%d", i+1)}
	}
	api.heads["main"] = "d0"
	got = withInput(t, api, commitsAction, "codecommit://api", "")
	if !got.OK || len(got.View.Records) != maxCommits || got.View.Records[maxCommits-1].ID != "d9" {
		t.Errorf("%+v %+v", got.View, got.Error)
	}
}

func TestHistoryDenied(t *testing.T) {
	api := history()
	api.err = &smithy.GenericAPIError{Code: "AccessDeniedException"}
	for _, action := range []string{branchesAction, commitsAction} {
		if got := withInput(t, api, action, "codecommit://api", sendState("")); got.OK || got.Error.Code != "denied" {
			t.Errorf("%s: %+v", action, got)
		}
	}
}

func TestChangesOfOneCommit(t *testing.T) {
	got := call(t, "codecommit.changes", "codecommit://api", nil, map[string]string{"commit": "fedcba9876543210"}, "")
	if !got.OK || !strings.Contains(got.View.Title, "fedcba98") || strings.Contains(got.View.Title, "@") {
		t.Errorf("%+v %+v", got.View, got.Error)
	}
}
