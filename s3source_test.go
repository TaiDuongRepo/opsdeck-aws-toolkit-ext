package main

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

// recentS3 trả mỗi trang một danh sách; endless thì luôn còn trang sau.
type recentS3 struct {
	fakeS3
	pages   [][]s3types.Object
	endless bool
	err     error
	calls   *int
}

func (f recentS3) ListObjectsV2(_ context.Context, in *s3.ListObjectsV2Input, _ ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
	if f.err != nil {
		return nil, f.err
	}
	if in.Delimiter != nil {
		return nil, errors.New("phải liệt kê cả thư mục con")
	}
	page := *f.calls
	*f.calls++
	out := &s3.ListObjectsV2Output{Contents: f.pages[page%len(f.pages)]}
	if f.endless || page+1 < len(f.pages) {
		out.NextContinuationToken = aws.String(fmt.Sprint(page + 1))
	}
	return out, nil
}

func object(key string, at, bytes int64) s3types.Object {
	t := time.Unix(at, 0)
	return s3types.Object{Key: &key, LastModified: &t, Size: &bytes}
}

func recent(t *testing.T, api recentS3, path string) Response {
	t.Helper()
	awsFiles(t)
	api.calls = new(int)
	arg := fmt.Sprintf(`{"protocol":1,"action":"s3.recent","setting":{"profile":"demo"},"item":{"name":"x","path":%q}}`, path)
	view, err := run(t.Context(), arg, strings.NewReader(""), func(context.Context, string, string) (clients, error) {
		return clients{s3: func(string) s3API { return api }, region: "us-east-1"}, nil
	})
	return respond(view, err, arg)
}

func TestRecentFiles(t *testing.T) {
	api := recentS3{pages: [][]s3types.Object{
		{object("cfg/", 900, 0), object("cfg/a.yml", 100, 2048)},
		{object("cfg/sub/b c.yml", 300, 5), object("cfg/z.yml", 200, 5)},
	}}
	got := recent(t, api, "s3://kho/cfg/")
	if !got.OK || len(got.View.Records) != 3 || got.View.More || got.View.Note != "" {
		t.Fatalf("%+v %+v", got.View, got.Error)
	}
	want := Record{
		ID: "cfg/sub/b c.yml", Title: "sub/b c.yml", At: 300, Repo: "kho", Note: size(5),
		URL: "https://ap-southeast-1.console.aws.amazon.com/s3/object/kho?region=ap-southeast-1&prefix=cfg%2Fsub%2Fb+c.yml",
	}
	if !reflect.DeepEqual(got.View.Records[0], want) {
		t.Errorf("mới nhất phải đứng đầu: %+v", got.View.Records[0])
	}
	if got.View.Records[2].ID != "cfg/a.yml" {
		t.Errorf("%+v", got.View.Records)
	}
}

func TestRecentPrefixIsAFolder(t *testing.T) {
	api := recentS3{pages: [][]s3types.Object{{object("cfg", 1, 1), object("cfg-cu/a", 3, 1), object("cfg/a", 2, 1)}}}
	got := recent(t, api, "s3://kho/cfg")
	if len(got.View.Records) != 2 || got.View.Records[0].ID != "cfg/a" || got.View.Records[1].ID != "cfg" {
		t.Errorf("%+v", got.View.Records)
	}
	if got = recent(t, recentS3{pages: [][]s3types.Object{{}}}, "s3://kho"); !got.OK || len(got.View.Records) != 0 {
		t.Errorf("bucket trống không phải lỗi: %+v", got)
	}
	if got = recent(t, api, "s3://"); got.OK || got.Error.Code != "bad_request" {
		t.Errorf("%+v", got)
	}
}

func TestRecentSaysWhenItCannotSeeAll(t *testing.T) {
	page := make([]s3types.Object, 30)
	for i := range page {
		page[i] = object(fmt.Sprintf("a/%d", i), int64(i), 1)
	}
	got := recent(t, recentS3{pages: [][]s3types.Object{page}, endless: true}, "s3://kho/a/")
	if !got.View.More || !strings.Contains(got.View.Note, "có thể sót") || len(got.View.Records) != maxRecent {
		t.Errorf("%d %v %q", len(got.View.Records), got.View.More, got.View.Note)
	}
	got = recent(t, recentS3{pages: [][]s3types.Object{page, page}}, "s3://kho/a/")
	if !got.View.More || got.View.Note != "" {
		t.Errorf("đã xem hết, chỉ trả bớt: %v %q", got.View.More, got.View.Note)
	}
}

func TestRecentErrors(t *testing.T) {
	for code, err := range map[string]error{
		"auth":    &smithy.GenericAPIError{Code: "ExpiredToken", Message: "The provided token has expired."},
		"denied":  &smithy.GenericAPIError{Code: "AccessDenied"},
		"timeout": context.DeadlineExceeded,
	} {
		if got := recent(t, recentS3{err: err}, "s3://kho/a/"); got.OK || got.Error.Code != code {
			t.Errorf("muốn %s, có %+v", code, got.Error)
		}
	}
}
