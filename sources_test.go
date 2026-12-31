package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/codecommit"
	"github.com/aws/aws-sdk-go-v2/service/codecommit/types"
	"github.com/aws/smithy-go"
)

// sourceCC có hai PR: số 7 vào main, số 8 mới hơn và vào release.
type sourceCC struct {
	fakeCC
	err   error
	empty bool
	ids   []string
}

func (f sourceCC) ListPullRequests(context.Context, *codecommit.ListPullRequestsInput, ...func(*codecommit.Options)) (*codecommit.ListPullRequestsOutput, error) {
	return &codecommit.ListPullRequestsOutput{PullRequestIds: f.ids}, f.err
}

func (sourceCC) GetPullRequest(_ context.Context, in *codecommit.GetPullRequestInput, _ ...func(*codecommit.Options)) (*codecommit.GetPullRequestOutput, error) {
	into, at := "refs/heads/main", time.Unix(1700000000, 0)
	if *in.PullRequestId == "8" {
		into, at = "refs/heads/release", time.Unix(1700009000, 0)
	}
	return &codecommit.GetPullRequestOutput{PullRequest: &types.PullRequest{
		PullRequestId: in.PullRequestId, Title: aws.String("Sửa " + *in.PullRequestId), LastActivityDate: &at,
		AuthorArn:          aws.String("arn:aws:sts::1:assumed-role/Dev/an"),
		PullRequestTargets: []types.PullRequestTarget{{RepositoryName: aws.String("api"), DestinationReference: &into}},
	}}, nil
}

func (f sourceCC) GetRepository(context.Context, *codecommit.GetRepositoryInput, ...func(*codecommit.Options)) (*codecommit.GetRepositoryOutput, error) {
	meta := &types.RepositoryMetadata{DefaultBranch: aws.String("main")}
	if f.empty {
		meta.DefaultBranch = nil
	}
	return &codecommit.GetRepositoryOutput{RepositoryMetadata: meta}, f.err
}

func (sourceCC) GetCommit(context.Context, *codecommit.GetCommitInput, ...func(*codecommit.Options)) (*codecommit.GetCommitOutput, error) {
	return &codecommit.GetCommitOutput{Commit: &types.Commit{
		Message:   aws.String("Gộp PR 6\n\nchi tiết"),
		Author:    &types.UserInfo{Name: aws.String("An"), Date: aws.String("1600000000 +0700")},
		Committer: &types.UserInfo{Name: aws.String("Bình"), Date: aws.String("1700000000 +0700")},
	}}, nil
}

func source(t *testing.T, api codeCommitAPI, action, path string) Response {
	t.Helper()
	awsFiles(t)
	arg := fmt.Sprintf(`{"protocol":1,"action":%q,"setting":{"profile":"demo"},"item":{"name":"x","path":%q}}`, action, path)
	view, err := run(t.Context(), arg, strings.NewReader(""), func(context.Context, string, string) (clients, error) {
		return clients{cc: api, region: "ap-southeast-1"}, nil
	})
	return respond(view, err, arg)
}

func TestPullsSource(t *testing.T) {
	api := sourceCC{ids: []string{"7", "8"}}
	got := source(t, api, "codecommit.pulls", "codecommit://api")
	if !got.OK || got.View.Kind != "records" || len(got.View.Records) != 2 || got.View.More {
		t.Fatalf("%+v %+v", got.View, got.Error)
	}
	want := Record{
		ID: "8", Title: "Sửa 8", State: "open", At: 1700009000, By: "an", Branch: "release", Repo: "api",
		URL: "https://ap-southeast-1.console.aws.amazon.com/codesuite/codecommit/repositories/api/pull-requests/8/details?region=ap-southeast-1",
	}
	if !reflect.DeepEqual(got.View.Records[0], want) {
		t.Errorf("PR mới nhất phải đứng đầu: %+v", got.View.Records[0])
	}
	got = source(t, api, "codecommit.pulls", "codecommit://api?ref=main")
	if len(got.View.Records) != 1 || got.View.Records[0].ID != "7" {
		t.Errorf("chỉ lấy PR vào main: %+v", got.View.Records)
	}
	many := make([]string, maxPRs+1)
	for i := range many {
		many[i] = "7"
	}
	if got = source(t, sourceCC{ids: many}, "codecommit.pulls", "codecommit://api"); len(got.View.Records) != maxPRs || !got.View.More {
		t.Errorf("phải báo còn PR khác: %d %v", len(got.View.Records), got.View.More)
	}
}

func TestHeadSource(t *testing.T) {
	got := source(t, sourceCC{}, "codecommit.head", "codecommit://api")
	if !got.OK || len(got.View.Records) != 1 {
		t.Fatalf("%+v %+v", got.View, got.Error)
	}
	r := got.View.Records[0]
	if r.ID != "0123456789abcdef" || r.Title != "Gộp PR 6" || r.Branch != "main" || r.At != 1700000000 || !strings.Contains(r.URL, "/commit/0123456789abcdef?") {
		t.Errorf("%+v", r)
	}
	if got := source(t, sourceCC{}, "codecommit.head", "codecommit://api?ref=release/1"); got.View.Records[0].Branch != "release/1" {
		t.Errorf("%+v", got.View.Records[0])
	}
	if got := source(t, sourceCC{empty: true}, "codecommit.head", "codecommit://api"); !got.OK || len(got.View.Records) != 0 {
		t.Errorf("repo trống không phải lỗi: %+v", got)
	}
}

func TestSourceErrors(t *testing.T) {
	for code, err := range map[string]error{
		"auth":    &smithy.GenericAPIError{Code: "ExpiredTokenException", Message: "The security token included in the request is expired"},
		"denied":  &smithy.GenericAPIError{Code: "AccessDeniedException"},
		"timeout": context.DeadlineExceeded,
		// Làm mới phiên SSO lúc mất mạng: lỗi có chữ "sso" nhưng việc phải làm là xem lại mạng.
		"network": fmt.Errorf("refresh cached SSO token failed: %w", &net.OpError{Op: "dial", Err: errors.New("no route to host")}),
	} {
		for _, action := range []string{"codecommit.pulls", "codecommit.head"} {
			if got := source(t, sourceCC{err: err}, action, "codecommit://api"); got.OK || got.Error.Code != code {
				t.Errorf("%s: muốn %s, có %+v", action, code, got.Error)
			}
		}
	}
}

func TestConsoleURLPartitions(t *testing.T) {
	for region, host := range map[string]string{"cn-north-1": "cn-north-1.console.amazonaws.cn", "us-gov-west-1": "us-gov-west-1.console.amazonaws-us-gov.com"} {
		if got := consoleURL(region, "a", "x"); !strings.HasPrefix(got, "https://"+host+"/") {
			t.Error(got)
		}
	}
}

func TestManifestSources(t *testing.T) {
	data, err := os.ReadFile("opsdeck.json")
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Actions []struct{ ID string }
		Sources []struct{ ID string }
	}
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Sources) != 5 {
		t.Fatalf("%+v", m.Sources)
	}
	for _, s := range m.Sources {
		if !isSource(s.ID) {
			t.Errorf("khai nguồn %s mà chương trình không có", s.ID)
		}
		// OpsDeck cũ hiện mọi action thành nút, nên nguồn không được nằm trong actions.
		for _, a := range m.Actions {
			if a.ID == s.ID {
				t.Errorf("%s nằm trong cả actions", s.ID)
			}
		}
	}
}
