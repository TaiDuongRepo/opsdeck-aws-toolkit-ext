package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/codecommit"
	"github.com/aws/aws-sdk-go-v2/service/codecommit/types"
	"github.com/aws/smithy-go"
)

const (
	maxCounted = 100 // PR đang mở được đếm
	maxChecked = 10  // PR được kiểm tra xung đột
	// Phần kiểm tra PR dừng sớm để status vẫn kịp trả về.
	prTimeout = 12 * time.Second
)

// repoStatus là tóm tắt hiện ngay dưới dòng codecommit://. Thiếu quyền ở một phần
// thì phần khác vẫn hiện.
func repoStatus(ctx context.Context, api codeCommitAPI, repo, ref string) (*View, error) {
	info, err := api.GetRepository(ctx, &codecommit.GetRepositoryInput{RepositoryName: &repo})
	if err != nil {
		return nil, err
	}
	view := &View{Kind: "fields", Title: repo}
	add := func(label, value string) { view.Fields = append(view.Fields, Field{Label: label, Value: value}) }

	label, branch := "Nhánh mặc định", aws.ToString(info.RepositoryMetadata.DefaultBranch)
	if ref != "" {
		label, branch = "Nhánh", ref
	}
	if branch == "" {
		add(label, "Chưa có commit nào")
	} else {
		add(label, branch)
		latest, err := latestCommit(ctx, api, repo, branch)
		// Nhánh đã chọn mà không còn thì cả dòng là lỗi.
		if err != nil && ref != "" && errorCode(err) == "BranchDoesNotExistException" {
			return nil, err
		}
		if err != nil {
			latest = reason(err)
		}
		add("Commit mới nhất", latest)
	}

	prCtx, cancel := context.WithTimeout(ctx, prTimeout)
	defer cancel()
	var ids []string
	var more bool
	if ref == "" {
		ids, more, err = openPullRequests(prCtx, api, repo)
	} else {
		var prs []*types.PullRequest
		prs, more, err = pullRequestsInto(prCtx, api, repo, ref)
		for _, pr := range prs {
			ids = append(ids, aws.ToString(pr.PullRequestId))
		}
	}
	if err != nil {
		add("PR đang mở", reason(err))
		return view, nil
	}
	count := strconv.Itoa(len(ids))
	if more && ref == "" {
		count = "hơn " + count
	} else if more {
		count = "ít nhất " + count
	}
	add("PR đang mở", count)
	if len(ids) > 0 {
		add("Gộp được", mergeSummary(prCtx, api, repo, ids))
	}
	return view, nil
}

func latestCommit(ctx context.Context, api codeCommitAPI, repo, branch string) (string, error) {
	b, err := api.GetBranch(ctx, &codecommit.GetBranchInput{RepositoryName: &repo, BranchName: &branch})
	if err != nil {
		return "", err
	}
	id := aws.ToString(b.Branch.CommitId)
	c, err := api.GetCommit(ctx, &codecommit.GetCommitInput{RepositoryName: &repo, CommitId: &id})
	if err != nil {
		return "", err
	}
	parts := []string{fmt.Sprintf("%.8s", id)}
	if a := c.Commit.Author; a != nil {
		parts = append(parts, aws.ToString(a.Name))
		if at := commitTime(aws.ToString(a.Date)); at != "" {
			parts = append(parts, at)
		}
	}
	subject, _, _ := strings.Cut(aws.ToString(c.Commit.Message), "\n")
	return strings.Join(append(parts, subject), " · "), nil
}

// commitTime đổi ngày kiểu git "1700000000 +0700" sang giờ của máy.
func commitTime(date string) string {
	seconds, _, _ := strings.Cut(date, " ")
	n, err := strconv.ParseInt(seconds, 10, 64)
	if err != nil {
		return ""
	}
	return time.Unix(n, 0).Format("2006-01-02 15:04")
}

func openPullRequests(ctx context.Context, api codeCommitAPI, repo string) ([]string, bool, error) {
	in := &codecommit.ListPullRequestsInput{RepositoryName: &repo, PullRequestStatus: types.PullRequestStatusEnumOpen}
	var ids []string
	for {
		out, err := api.ListPullRequests(ctx, in)
		if err != nil {
			return nil, false, err
		}
		ids = append(ids, out.PullRequestIds...)
		if out.NextToken == nil {
			return ids, false, nil
		}
		if len(ids) >= maxCounted {
			return ids, true, nil
		}
		in.NextToken = out.NextToken
	}
}

// mergeSummary hỏi từng PR có gộp ba chiều được không. Chỉ đọc, không gộp gì.
func mergeSummary(ctx context.Context, api codeCommitAPI, repo string, ids []string) string {
	checked := ids[:min(len(ids), maxChecked)]
	results := make([]error, len(checked))
	mergeable := make([]bool, len(checked))
	var wg sync.WaitGroup
	for i, id := range checked {
		wg.Add(1)
		go func() {
			defer wg.Done()
			mergeable[i], results[i] = canMerge(ctx, api, repo, id)
		}()
	}
	wg.Wait()
	var clean, conflict, unknown int
	var why error
	for i := range checked {
		switch {
		case results[i] != nil:
			unknown, why = unknown+1, results[i]
		case mergeable[i]:
			clean++
		default:
			conflict++
		}
	}
	if unknown == len(checked) {
		return "Chưa kiểm tra được: " + reason(why)
	}
	text := fmt.Sprintf("%d gộp được, %d xung đột", clean, conflict)
	if unknown > 0 {
		text += fmt.Sprintf(", %d chưa kiểm tra được", unknown)
	}
	if len(ids) > len(checked) {
		text += fmt.Sprintf(" (trong %d PR đầu)", len(checked))
	}
	return text
}

func canMerge(ctx context.Context, api codeCommitAPI, repo, id string) (bool, error) {
	out, err := api.GetPullRequest(ctx, &codecommit.GetPullRequestInput{PullRequestId: &id})
	if err != nil {
		return false, err
	}
	t := target(out.PullRequest, repo)
	if t == nil {
		return false, errors.New("PR không thuộc repository này")
	}
	merge, err := api.GetMergeConflicts(ctx, &codecommit.GetMergeConflictsInput{
		RepositoryName:             &repo,
		SourceCommitSpecifier:      t.SourceCommit,
		DestinationCommitSpecifier: t.DestinationCommit,
		MergeOption:                types.MergeOptionTypeEnumThreeWayMerge,
		MaxConflictFiles:           aws.Int32(1),
	})
	if err != nil {
		return false, err
	}
	return merge.Mergeable, nil
}

// errorCode là mã lỗi của AWS, rỗng nếu lỗi không đến từ AWS.
func errorCode(err error) string {
	var api smithy.APIError
	if errors.As(err, &api) {
		return api.ErrorCode()
	}
	return ""
}

func denied(err error) bool {
	code := errorCode(err)
	return code == "AccessDenied" || code == "AccessDeniedException"
}

func reason(err error) string {
	switch {
	case denied(err):
		return "không đủ quyền"
	case errors.Is(err, context.DeadlineExceeded):
		return "quá thời gian"
	}
	return err.Error()
}
