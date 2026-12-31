package main

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/codecommit"
	"github.com/aws/aws-sdk-go-v2/service/codecommit/types"
)

// Nguồn dữ liệu cho panel ở màn chính (khai trong "sources" của opsdeck.json). Chỉ đọc.

// Màn chính gọi cho nhiều project cùng lúc, nên bỏ cuộc sớm hơn các action bấm tay.
const sourceTimeout = 15 * time.Second

func isSource(action string) bool {
	return action == "codecommit.pulls" || action == "codecommit.head" || action == branchesAction || action == commitsAction || action == recentAction
}

func readSource(ctx context.Context, api codeCommitAPI, region, repo, ref, action string, stdin io.Reader) (*View, error) {
	ctx, cancel := context.WithTimeout(ctx, sourceTimeout)
	defer cancel()
	switch action {
	case "codecommit.head":
		return headRecord(ctx, api, region, repo, ref)
	case branchesAction:
		return newBranches(ctx, api, region, repo, stdin, time.Now())
	case commitsAction:
		return latestCommits(ctx, api, region, repo, ref)
	}
	return pullRecords(ctx, api, region, repo, ref)
}

// pullRecords là PR đang mở, mới hoạt động nhất trước. Có ref thì chỉ PR gộp vào nhánh đó.
func pullRecords(ctx context.Context, api codeCommitAPI, region, repo, ref string) (*View, error) {
	var prs []*types.PullRequest
	var more bool
	var err error
	if ref != "" {
		prs, more, err = pullRequestsInto(ctx, api, repo, ref)
	} else {
		var ids []string
		if ids, more, err = openPullRequests(ctx, api, repo); err == nil {
			if len(ids) > maxPRs {
				ids, more = ids[:maxPRs], true
			}
			prs, err = getPullRequests(ctx, api, ids)
		}
	}
	if err != nil {
		return nil, err
	}
	slices.SortFunc(prs, func(a, b *types.PullRequest) int {
		return aws.ToTime(b.LastActivityDate).Compare(aws.ToTime(a.LastActivityDate))
	})
	view := &View{Kind: "records", More: more, Records: []Record{}}
	for _, pr := range prs {
		id := aws.ToString(pr.PullRequestId)
		r := Record{
			ID: id, Title: aws.ToString(pr.Title), State: "open", By: author(pr), Repo: repo,
			URL: consoleURL(region, repo, "pull-requests/"+url.PathEscape(id)+"/details"),
		}
		if t := target(pr, repo); t != nil {
			r.Branch = strings.TrimPrefix(aws.ToString(t.DestinationReference), "refs/heads/")
		}
		if pr.LastActivityDate != nil {
			r.At = pr.LastActivityDate.Unix()
		}
		view.Records = append(view.Records, r)
	}
	return view, nil
}

// headRecord là commit mới nhất của ref, không có ref thì của nhánh mặc định. Repo trống thì danh sách rỗng.
func headRecord(ctx context.Context, api codeCommitAPI, region, repo, ref string) (*View, error) {
	view := &View{Kind: "records", Records: []Record{}}
	branch := ref
	if branch == "" {
		info, err := api.GetRepository(ctx, &codecommit.GetRepositoryInput{RepositoryName: &repo})
		if err != nil {
			return nil, err
		}
		if branch = aws.ToString(info.RepositoryMetadata.DefaultBranch); branch == "" {
			return view, nil
		}
	}
	b, err := api.GetBranch(ctx, &codecommit.GetBranchInput{RepositoryName: &repo, BranchName: &branch})
	if err != nil {
		return nil, err
	}
	id := aws.ToString(b.Branch.CommitId)
	c, err := api.GetCommit(ctx, &codecommit.GetCommitInput{RepositoryName: &repo, CommitId: &id})
	if err != nil {
		return nil, err
	}
	r := Record{ID: id, Branch: branch, Repo: repo, URL: consoleURL(region, repo, "commit/"+url.PathEscape(id))}
	r.Title, _, _ = strings.Cut(aws.ToString(c.Commit.Message), "\n")
	if a := c.Commit.Author; a != nil {
		r.By = aws.ToString(a.Name)
	}
	// Giờ của người commit (lúc gộp), không phải giờ viết: OpsDeck so nó với giờ build.
	if m := c.Commit.Committer; m != nil {
		r.At = gitSeconds(aws.ToString(m.Date))
	}
	view.Records = append(view.Records, r)
	return view, nil
}

// gitSeconds đọc ngày kiểu git "1700000000 +0700"; 0 nếu không đọc được.
func gitSeconds(date string) int64 {
	seconds, _, _ := strings.Cut(date, " ")
	n, _ := strconv.ParseInt(seconds, 10, 64)
	return n
}

// consoleDomain là tên miền AWS Console của phân vùng chứa region.
func consoleDomain(region string) string {
	switch {
	case strings.HasPrefix(region, "cn-"):
		return "console.amazonaws.cn"
	case strings.HasPrefix(region, "us-gov-"):
		return "console.amazonaws-us-gov.com"
	}
	return "console.aws.amazon.com"
}

// consoleURL là trang của repository trên AWS Console, đúng phân vùng của region.
func consoleURL(region, repo, page string) string {
	r := url.QueryEscape(region)
	return fmt.Sprintf("https://%s.%s/codesuite/codecommit/repositories/%s/%s?region=%s", r, consoleDomain(region), url.PathEscape(repo), page, r)
}
