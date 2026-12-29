package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/codecommit"
	"github.com/aws/aws-sdk-go-v2/service/codecommit/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

type fakeS3 struct {
	s3API
	body string
}

func (f fakeS3) ListBuckets(context.Context, *s3.ListBucketsInput, ...func(*s3.Options)) (*s3.ListBucketsOutput, error) {
	return &s3.ListBucketsOutput{Buckets: []s3types.Bucket{{Name: aws.String("logs")}}}, nil
}

func (f fakeS3) HeadBucket(context.Context, *s3.HeadBucketInput, ...func(*s3.Options)) (*s3.HeadBucketOutput, error) {
	return &s3.HeadBucketOutput{BucketRegion: aws.String("ap-southeast-1")}, nil
}

func (f fakeS3) ListObjectsV2(_ context.Context, in *s3.ListObjectsV2Input, _ ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
	if in.ContinuationToken != nil {
		return &s3.ListObjectsV2Output{}, nil
	}
	return &s3.ListObjectsV2Output{
		CommonPrefixes:        []s3types.CommonPrefix{{Prefix: aws.String("a/b/c/")}},
		Contents:              []s3types.Object{{Key: aws.String("a/b/"), Size: aws.Int64(0)}, {Key: aws.String("a/b/x.yml"), Size: aws.Int64(3)}},
		NextContinuationToken: aws.String("t1"),
	}, nil
}

func (f fakeS3) GetObject(context.Context, *s3.GetObjectInput, ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	return &s3.GetObjectOutput{Body: io.NopCloser(strings.NewReader(f.body))}, nil
}

type fakeCC struct{ codeCommitAPI }

func (fakeCC) GetPullRequest(context.Context, *codecommit.GetPullRequestInput, ...func(*codecommit.Options)) (*codecommit.GetPullRequestOutput, error) {
	return &codecommit.GetPullRequestOutput{PullRequest: &types.PullRequest{
		PullRequestId: aws.String("7"), Title: aws.String("Sửa config"), AuthorArn: aws.String("arn:aws:iam::1:user/an"),
		PullRequestTargets: []types.PullRequestTarget{{
			RepositoryName: aws.String("api"), MergeBase: aws.String("base"), SourceCommit: aws.String("head"),
			SourceReference: aws.String("refs/heads/feat"), DestinationReference: aws.String("refs/heads/main"),
		}},
	}}, nil
}

func (fakeCC) GetDifferences(_ context.Context, in *codecommit.GetDifferencesInput, _ ...func(*codecommit.Options)) (*codecommit.GetDifferencesOutput, error) {
	if in.BeforeCommitSpecifier != nil && *in.BeforeCommitSpecifier != "base" {
		return nil, errors.New("phải so từ merge base")
	}
	return &codecommit.GetDifferencesOutput{Differences: []types.Difference{{
		ChangeType: types.ChangeTypeEnumModified,
		BeforeBlob: &types.BlobMetadata{BlobId: aws.String("old"), Path: aws.String("app.yml")},
		AfterBlob:  &types.BlobMetadata{BlobId: aws.String("new"), Path: aws.String("app.yml")},
	}}}, nil
}

func (fakeCC) GetBlob(_ context.Context, in *codecommit.GetBlobInput, _ ...func(*codecommit.Options)) (*codecommit.GetBlobOutput, error) {
	return &codecommit.GetBlobOutput{Content: []byte("port: " + *in.BlobId + "\n")}, nil
}

func (fakeCC) GetRepository(_ context.Context, in *codecommit.GetRepositoryInput, _ ...func(*codecommit.Options)) (*codecommit.GetRepositoryOutput, error) {
	if *in.RepositoryName == "khong-co" {
		return nil, &types.RepositoryDoesNotExistException{}
	}
	return &codecommit.GetRepositoryOutput{RepositoryMetadata: &types.RepositoryMetadata{DefaultBranch: aws.String("main")}}, nil
}

func (fakeCC) GetBranch(context.Context, *codecommit.GetBranchInput, ...func(*codecommit.Options)) (*codecommit.GetBranchOutput, error) {
	return &codecommit.GetBranchOutput{Branch: &types.BranchInfo{CommitId: aws.String("0123456789abcdef")}}, nil
}

func (fakeCC) GetCommit(context.Context, *codecommit.GetCommitInput, ...func(*codecommit.Options)) (*codecommit.GetCommitOutput, error) {
	return &codecommit.GetCommitOutput{Commit: &types.Commit{
		Message: aws.String("Đổi port\n\nchi tiết"),
		Author:  &types.UserInfo{Name: aws.String("An"), Date: aws.String("1700000000 +0700")},
	}}, nil
}

func (fakeCC) ListPullRequests(_ context.Context, in *codecommit.ListPullRequestsInput, _ ...func(*codecommit.Options)) (*codecommit.ListPullRequestsOutput, error) {
	if *in.RepositoryName == "kin" {
		return nil, &smithy.GenericAPIError{Code: "AccessDeniedException"}
	}
	return &codecommit.ListPullRequestsOutput{PullRequestIds: []string{"7", "8"}}, nil
}

func (fakeCC) GetMergeConflicts(context.Context, *codecommit.GetMergeConflictsInput, ...func(*codecommit.Options)) (*codecommit.GetMergeConflictsOutput, error) {
	return &codecommit.GetMergeConflictsOutput{Mergeable: false}, nil
}

// awsFiles dựng cấu hình AWS CLI giả, để test không đọc ~/.aws của máy.
func awsFiles(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	config := `[default]
region = eu-west-1
[profile demo]
region = ap-southeast-1
s3 =
  region = khong-lay
[profile dev-sso]
sso_session = corp
sso_account_id = 333333333333
[profile role]
role_arn = arn:aws:iam::444444444444:role/x
source_profile = demo
[sso-session corp]
sso_start_url = https://example.invalid/start
`
	credentials := `[demo]
aws_access_key_id = TESTKEYID
aws_secret_access_key = test-secret-value
[only-keys]
aws_session_token = test-token-value
`
	for name, body := range map[string]string{"config": config, "credentials": credentials} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(dir, "config"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(dir, "credentials"))
}

func TestProfiles(t *testing.T) {
	awsFiles(t)
	view, err := run(context.Background(), `{"protocol":1,"action":"aws.profiles","setting":{},"item":{"name":"","path":""},"params":{}}`, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var labels []string
	for _, o := range view.Options {
		labels = append(labels, o.Label)
	}
	want := "default · eu-west-1|demo · ap-southeast-1|dev-sso · 333333333333|only-keys|role · 444444444444"
	if got := strings.Join(labels, "|"); got != want {
		t.Errorf("got %s", got)
	}
	out, _ := json.Marshal(view)
	for _, secret := range []string{"TESTKEYID", "test-secret-value", "test-token-value"} {
		if strings.Contains(string(out), secret) {
			t.Errorf("lộ %s", secret)
		}
	}
}

func TestRegionAndUnknownProfile(t *testing.T) {
	awsFiles(t)
	t.Setenv("AWS_REGION", "us-west-2")
	var got string
	dial := func(_ context.Context, _, region string) (clients, error) {
		got = region
		return fake("")(context.Background(), "", "")
	}
	req := `{"protocol":1,"action":"s3.open","setting":{"profile":"demo"%s},"item":{"path":"s3://"}}`
	for extra, want := range map[string]string{"": "ap-southeast-1", `,"region":"eu-north-1"`: "eu-north-1"} {
		if _, err := run(context.Background(), fmt.Sprintf(req, extra), nil, dial); err != nil || got != want {
			t.Errorf("region %q, muốn %q: %v", got, want, err)
		}
	}
	r := call(t, "s3.open", "s3://", map[string]string{"profile": "la"}, nil, "")
	if r.OK || r.Error.Code != "no_profile" {
		t.Errorf("%+v", r)
	}
}

func TestRepoStatus(t *testing.T) {
	fields := func(r Response) string {
		var all []string
		for _, f := range r.View.Fields {
			all = append(all, f.Label+"="+f.Value)
		}
		return strings.Join(all, "\n")
	}
	r := call(t, "codecommit.status", "codecommit://api", nil, nil, "")
	if !r.OK || r.View.Kind != "fields" {
		t.Fatalf("%+v", r.Error)
	}
	for _, want := range []string{"Nhánh mặc định=main", "01234567 · An · ", " · Đổi port", "PR đang mở=2", "Gộp được="} {
		if !strings.Contains(fields(r), want) {
			t.Errorf("thiếu %q:\n%s", want, fields(r))
		}
	}
	if r := call(t, "codecommit.status", "codecommit://kin", nil, nil, ""); !r.OK || !strings.Contains(fields(r), "PR đang mở=không đủ quyền") {
		t.Errorf("thiếu quyền một phần: %+v %+v", r.View, r.Error)
	}
	if r := call(t, "codecommit.status", "codecommit://khong-co", nil, nil, ""); r.OK || r.Error.Code != "not_found" {
		t.Errorf("%+v", r.Error)
	}
}

func TestExpiredSSO(t *testing.T) {
	awsFiles(t)
	e := explain(errors.New("failed to refresh cached credentials, the SSO session has expired"), "dev-sso")
	if e.Code != "auth" || !strings.HasSuffix(e.Message, "aws sso login --profile dev-sso") {
		t.Errorf("%+v", e)
	}
}

func fake(body string) connector {
	return func(context.Context, string, string) (clients, error) {
		return clients{
			s3:      func(string) s3API { return fakeS3{body: body} },
			cc:      fakeCC{},
			account: func(context.Context) (string, error) { return "111111111111", nil },
		}, nil
	}
}

func call(t *testing.T, action, path string, setting, params map[string]string, body string) Response {
	t.Helper()
	awsFiles(t)
	if setting == nil {
		setting = map[string]string{"profile": "demo"}
	}
	req := map[string]any{"protocol": 1, "action": action, "setting": setting, "item": map[string]string{"name": "x", "path": path}, "params": params}
	arg, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	view, err := run(context.Background(), string(arg), nil, fake(body))
	return respond(view, err, string(arg))
}

func cells(r Response) string {
	var all []string
	for _, row := range r.View.Rows {
		all = append(all, strings.Join(row.Cells, "|"))
	}
	return strings.Join(all, "\n")
}

func TestS3Folder(t *testing.T) {
	r := call(t, "s3.open", "s3://logs/a/b/", nil, nil, "")
	if !r.OK {
		t.Fatal(r.Error)
	}
	got := cells(r)
	for _, want := range []string{"← Lên", "c/||", "x.yml|3|", "Trang sau →"} {
		if !strings.Contains(got, want) {
			t.Errorf("thiếu %q trong:\n%s", want, got)
		}
	}
	if len(r.View.Rows) != 4 {
		t.Errorf("không được lặp chính thư mục đang xem:\n%s", got)
	}
	if up := r.View.Rows[0].Params["key"]; up != "a/" {
		t.Errorf("thư mục cha = %q", up)
	}
}

func TestS3Read(t *testing.T) {
	for body, want := range map[string]string{
		"a: 1\n":                          "a: 1\n",
		"\x00\x01":                        "nhị phân",
		strings.Repeat("x", maxPreview+1): "lớn hơn 256 KB",
	} {
		r := call(t, "s3.open", "s3://logs/a.yml", nil, nil, body)
		if !r.OK || r.View.Kind != "text" || !strings.Contains(r.View.Text, want) {
			t.Errorf("muốn %q, được %+v %+v", want, r.View, r.Error)
		}
	}
}

func TestPullRequestAndDiff(t *testing.T) {
	r := call(t, "codecommit.pr", "codecommit://api", nil, map[string]string{"id": "7"}, "")
	if !r.OK || !strings.Contains(cells(r), "feat → main") || !strings.Contains(cells(r), "Sửa|app.yml") {
		t.Fatalf("%+v %+v", r.View, r.Error)
	}
	file := r.View.Rows[len(r.View.Rows)-1]
	d := call(t, file.Action, "codecommit://api", nil, file.Params, "")
	if !d.OK || d.View.Kind != "diff" || !strings.Contains(d.View.Text, "-port: old") || !strings.Contains(d.View.Text, "+port: new") {
		t.Fatalf("%+v %+v", d.View, d.Error)
	}
	if strings.Contains(d.View.Text, "-1,2") {
		t.Errorf("diff thừa dòng:\n%s", d.View.Text)
	}
	if other := call(t, "codecommit.pr", "codecommit://khac", nil, map[string]string{"id": "7"}, ""); other.OK {
		t.Error("PR của repo khác phải bị từ chối")
	}
}

func TestRefusals(t *testing.T) {
	wrong := call(t, "s3.open", "s3://logs/", map[string]string{"profile": "demo", "account_id": "222222222222"}, nil, "")
	if wrong.OK || wrong.Error.Code != "account_mismatch" {
		t.Errorf("account: %+v", wrong)
	}
	for _, r := range []Response{
		call(t, "s3.open", "/etc/passwd", nil, nil, ""),
		call(t, "s3.delete", "s3://logs/", nil, nil, ""),
		call(t, "codecommit.prs", "s3://logs/", nil, nil, ""),
		call(t, "s3.open", "s3://logs/", map[string]string{}, nil, ""),
	} {
		if r.OK || r.Error.Code != "bad_request" {
			t.Errorf("%+v", r)
		}
	}
}

// Mọi action khai báo phải được xử lý và chỉ đọc; action ghi duy nhất là s3.save.
func TestManifest(t *testing.T) {
	data, err := os.ReadFile("opsdeck.json")
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Protocol int
		Actions  []struct {
			ID       string
			Readonly bool
			Write    bool
			Applies  []string `json:"applies_to"`
		}
	}
	if err := json.Unmarshal(data, &m); err != nil || m.Protocol != protocolVersion {
		t.Fatal(m.Protocol, err)
	}
	for _, a := range m.Actions {
		if save := a.ID == saveAction; a.Write != save || a.Readonly == save {
			t.Errorf("%s khai sai readonly/write", a.ID)
		}
		// OpsDeck chỉ cho lưu khi applies_to khớp đường dẫn của dòng.
		if a.ID == saveAction && strings.Join(a.Applies, " ") != "s3://" {
			t.Error(a.Applies)
		}
		if !slices.Contains([]string{"s3.open", saveAction, "aws.profiles", "aws.detect", "s3.browse"}, a.ID) && !strings.HasPrefix(a.ID, "codecommit.") {
			t.Errorf("chưa xử lý %s", a.ID)
		}
	}
}
