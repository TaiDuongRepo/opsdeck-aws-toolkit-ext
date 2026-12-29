package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/codecommit"
	"github.com/aws/aws-sdk-go-v2/service/codecommit/types"
	"github.com/aws/smithy-go"
)

func (fakeCC) ListRepositories(context.Context, *codecommit.ListRepositoriesInput, ...func(*codecommit.Options)) (*codecommit.ListRepositoriesOutput, error) {
	return &codecommit.ListRepositoriesOutput{Repositories: []types.RepositoryNameIdPair{{RepositoryName: aws.String("web")}, {RepositoryName: aws.String("api")}}}, nil
}

func (fakeCC) ListBranches(_ context.Context, in *codecommit.ListBranchesInput, _ ...func(*codecommit.Options)) (*codecommit.ListBranchesOutput, error) {
	if *in.RepositoryName == "kin" {
		return nil, &smithy.GenericAPIError{Code: "AccessDeniedException"}
	}
	return &codecommit.ListBranchesOutput{Branches: []string{"feature/a b+c", "main", "feat"}}, nil
}

func listed(r Response) string {
	var all []string
	for _, i := range r.View.Items {
		all = append(all, fmt.Sprintf("%s %s %v %v %q", i.Title, i.Path, i.Open, i.Select, i.SuggestedName))
	}
	return strings.Join(all, "\n")
}

func browse(t *testing.T, action, path, query string) Response {
	t.Helper()
	r := call(t, action, "", nil, map[string]string{"path": path, "query": query, "cursor": ""}, "")
	if r.OK && r.View.Kind != "browse" {
		t.Fatalf("%+v", r.View)
	}
	return r
}

func TestBrowseS3(t *testing.T) {
	root := browse(t, "s3.browse", "", "")
	if got := listed(root); got != `logs s3://logs/ true true "logs"` {
		t.Error(got)
	}
	out, _ := json.Marshal(root.View)
	for _, key := range []string{`"path":""`, `"next":""`, `"crumbs":[`} {
		if !strings.Contains(string(out), key) {
			t.Errorf("thiếu %s: %s", key, out)
		}
	}
	// Không khớp thì items là mảng rỗng, không phải thiếu khóa.
	none, _ := json.Marshal(browse(t, "s3.browse", "", "zzz").View)
	if !strings.Contains(string(none), `"items":[]`) {
		t.Errorf("%s", none)
	}
	dir := browse(t, "s3.browse", "s3://logs/a/b/", "")
	want := `c/ s3://logs/a/b/c/ true true "c/"` + "\n" + `x.yml s3://logs/a/b/x.yml false true "b/x.yml"`
	if got := listed(dir); got != want {
		t.Error(got)
	}
	if got := fmt.Sprint(dir.View.Crumbs); got != "[{S3 } {logs s3://logs/} {a s3://logs/a/} {b s3://logs/a/b/}]" {
		t.Error(got)
	}
	if got := listed(browse(t, "s3.browse", "s3://logs/a/b/", "YML")); got != `x.yml s3://logs/a/b/x.yml false true "b/x.yml"` {
		t.Error(got)
	}
	if r := browse(t, "s3.browse", "/etc", ""); r.OK {
		t.Error("đường dẫn lạ phải bị từ chối")
	}
}

func TestBrowseCodeCommit(t *testing.T) {
	if got := listed(browse(t, "codecommit.browse", "", "")); got != "api codecommit://api true true \"api\"\nweb codecommit://web true true \"web\"" {
		t.Error(got)
	}
	r := browse(t, "codecommit.browse", "codecommit://api", "")
	want := `main codecommit://api?ref=main false true "api · main"` + "\n" +
		`feature/a b+c codecommit://api?ref=feature/a b%2Bc false true "api · feature/a b+c"` + "\n" +
		`feat codecommit://api?ref=feat false true "api · feat"`
	if got := listed(r); got != want || r.View.Items[0].Detail != "Nhánh mặc định" {
		t.Error(got)
	}
	denied := browse(t, "codecommit.browse", "codecommit://kin", "")
	if denied.OK || denied.Error.Code != "denied" || !strings.Contains(denied.Error.Message, "codecommit:ListBranches") {
		t.Errorf("%+v", denied.Error)
	}
}

func TestParseRepo(t *testing.T) {
	for path, want := range map[string]string{
		"codecommit://api":                   "api||true",
		"codecommit://api/":                  "api||true",
		"codecommit://api?ref=release%2F1.0": "api|release/1.0|true",
		"codecommit://api?ref=a+b":           "api|a+b|true",
		repoPath("api", "x/y&z#1%"):          "api|x/y&z#1%|true",
		"codecommit://api?ref=":              "||false",
		"codecommit://api?khac=1":            "||false",
		"codecommit://a/b":                   "||false",
		"s3://api":                           "||false",
	} {
		repo, ref, ok := parseRepo(path)
		if got := fmt.Sprintf("%s|%s|%v", repo, ref, ok); got != want {
			t.Errorf("%s: %s", path, got)
		}
	}
}

// PR 7 và 8 của bản giả đều gộp vào main.
func TestRef(t *testing.T) {
	for ref, count := range map[string]int{"main": 2, "khac": 0} {
		r := call(t, "codecommit.prs", "codecommit://api?ref="+ref, nil, nil, "")
		if !r.OK || len(r.View.Rows) != count || !strings.HasSuffix(r.View.Title, "vào "+ref) {
			t.Errorf("%s: %+v %+v", ref, r.View, r.Error)
		}
		s := call(t, "codecommit.status", "codecommit://api?ref="+ref, nil, nil, "")
		got := fmt.Sprint(s.View.Fields)
		if !strings.Contains(got, "{Nhánh "+ref+"}") || !strings.Contains(got, fmt.Sprintf("{PR đang mở %d}", count)) {
			t.Error(got)
		}
	}
	if r := call(t, "codecommit.changes", "codecommit://api?ref=feature%2Fx", nil, nil, ""); !r.OK || !strings.HasPrefix(r.View.Title, "api@feature/x · ") {
		t.Errorf("%+v %+v", r.View, r.Error)
	}
}

func TestDetect(t *testing.T) {
	// Account id cũ trong setting không được chặn việc dò.
	r := call(t, "aws.detect", "", map[string]string{"profile": "demo", "account_id": "222222222222"}, nil, "")
	if !r.OK || r.View.Kind != "values" || r.View.Values["account_id"] != "111111111111" || r.View.Values["region"] != "ap-southeast-1" {
		t.Fatalf("%+v %+v", r.View, r.Error)
	}
	broken := clients{account: func(context.Context) (string, error) { return "", errors.New("sso hết hạn") }}
	if v, err := detect(context.Background(), "eu-west-1", broken); err != nil || v.Values["region"] != "eu-west-1" || len(v.Values) != 1 {
		t.Errorf("%+v %v", v, err)
	}
	if _, err := detect(context.Background(), "", broken); err == nil {
		t.Error("không lấy được gì thì phải báo lỗi")
	}
	if e := explain(fmt.Errorf("x: %w", context.DeadlineExceeded), "demo"); e.Code != "timeout" {
		t.Error(e)
	}
}

// Đường dẫn ghi ra phải đọc được, và đọc lại đúng tên nhánh.
func TestRepoPathReadable(t *testing.T) {
	for branch, want := range map[string]string{
		"feature/abc":        "feature/abc",
		"feature/thanh toán": "feature/thanh toán",
		"a+b":                "a%2Bb",
		"100%":               "100%25",
		"a%2Fb":              "a%252Fb",
		"x&y#1":              "x%26y%231",
	} {
		path := repoPath("api", branch)
		if path != "codecommit://api?ref="+want {
			t.Errorf("%q ghi thành %s", branch, path)
		}
		if _, ref, ok := parseRepo(path); !ok || ref != branch {
			t.Errorf("%q đọc lại thành %q", branch, ref)
		}
	}
	// Dạng đã mã hóa hết vẫn đọc được.
	if _, ref, ok := parseRepo("codecommit://api?ref=feature%2Fthanh%20to%C3%A1n"); !ok || ref != "feature/thanh toán" {
		t.Error(ref)
	}
}
