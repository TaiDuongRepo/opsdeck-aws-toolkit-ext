package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/codecommit"
	"github.com/aws/aws-sdk-go-v2/service/codecommit/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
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

func (f fakeS3) ListObjectsV2(context.Context, *s3.ListObjectsV2Input, ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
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
	if aws.ToString(in.BeforeCommitSpecifier) != "base" {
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
	if setting == nil {
		setting = map[string]string{"profile": "sit"}
	}
	req := map[string]any{"protocol": 1, "action": action, "setting": setting, "item": map[string]string{"name": "x", "path": path}, "params": params}
	arg, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	view, err := run(context.Background(), string(arg), fake(body))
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
	wrong := call(t, "s3.open", "s3://logs/", map[string]string{"profile": "sit", "account_id": "222222222222"}, nil, "")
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

// Mọi action khai báo phải chỉ đọc và được xử lý.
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
		}
	}
	if err := json.Unmarshal(data, &m); err != nil || m.Protocol != protocolVersion {
		t.Fatal(m.Protocol, err)
	}
	for _, a := range m.Actions {
		if !a.Readonly {
			t.Errorf("%s không chỉ đọc", a.ID)
		}
		if a.ID != "s3.open" && !strings.HasPrefix(a.ID, "codecommit.") {
			t.Errorf("chưa xử lý %s", a.ID)
		}
	}
}
