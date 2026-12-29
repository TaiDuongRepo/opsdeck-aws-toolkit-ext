package main

// Danh sách để chọn khi cấu hình: bucket, folder, file, repository, nhánh. Chỉ đọc.
// OpsDeck gửi path (rỗng là gốc), query (lọc) và cursor (trang sau) trong params.

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/codecommit"
	"github.com/aws/aws-sdk-go-v2/service/codecommit/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

const (
	browsePage    = 200
	browseTimeout = 15 * time.Second
	// Lọc theo tên phải tự đọc từng trang; dừng sau ngần này để còn kịp trả lời, phần sau xem bằng cursor.
	filterPages = 5
	// OpsDeck chỉ hiện 1000 dòng một lần: dưới browsePage mục đã có, cộng thêm một trang lọc, không được vượt.
	filterKeys = 800
)

// Browse là phần riêng của view "browse". Luôn đủ bốn khóa, kể cả khi rỗng.
type Browse struct {
	Path   string  `json:"path"`
	Crumbs []Crumb `json:"crumbs"`
	Items  []Item  `json:"items"`
	Next   string  `json:"next"`
}

type Crumb struct {
	Title string `json:"title"`
	Path  string `json:"path"`
}

type Item struct {
	Title         string `json:"title"`
	Path          string `json:"path"`
	Detail        string `json:"detail"`
	SuggestedName string `json:"suggested_name"`
	Open          bool   `json:"open"`
	Select        bool   `json:"select"`
}

func browseView(path string, crumbs []Crumb, items []Item, next string) *View {
	if items == nil {
		items = []Item{}
	}
	return &View{Kind: "browse", Browse: &Browse{Path: path, Crumbs: crumbs, Items: items, Next: next}}
}

func matches(name, query string) bool {
	return strings.Contains(strings.ToLower(name), strings.ToLower(query))
}

// listRefused đổi lỗi 403 thành câu nêu quyền cần kiểm tra; lỗi khác để explain xử lý.
func listRefused(err error, what, permission, profile string) error {
	if !forbidden(err) {
		return err
	}
	return &Error{Code: "denied", Message: "Profile " + profile + " bị từ chối khi liệt kê " + what + ". Hãy kiểm tra quyền " + permission + ", hoặc nhập đường dẫn bằng tay."}
}

func browseS3(ctx context.Context, c clients, req Request) (*View, error) {
	path, query, cursor := req.Params["path"], req.Params["query"], req.Params["cursor"]
	rest := ""
	if path != "" {
		var ok bool
		if rest, ok = strings.CutPrefix(path, "s3://"); !ok {
			return nil, badRequest("Đường dẫn S3 bắt đầu bằng s3://.")
		}
	}
	bucket, prefix, _ := strings.Cut(rest, "/")
	if bucket == "" {
		return browseBuckets(ctx, c.s3(""), req.Setting["profile"], query, cursor)
	}
	// Đường dẫn tới file thì mở thư mục chứa nó.
	prefix = prefix[:strings.LastIndex(prefix, "/")+1]
	api := c.s3(bucketRegion(ctx, c.s3(""), bucket))

	root := "s3://" + bucket + "/"
	crumbs := []Crumb{{"S3", ""}, {bucket, root}}
	parent, walked := bucket, root
	for _, part := range strings.SplitAfter(prefix, "/") {
		if part == "" {
			continue
		}
		walked += part
		parent = strings.TrimSuffix(part, "/")
		crumbs = append(crumbs, Crumb{parent, walked})
	}

	in := &s3.ListObjectsV2Input{Bucket: &bucket, Prefix: &prefix, Delimiter: aws.String("/"), MaxKeys: aws.Int32(browsePage)}
	if cursor != "" {
		in.ContinuationToken = &cursor
	}
	pages := 1
	if query != "" {
		pages, in.MaxKeys = filterPages, aws.Int32(filterKeys)
	}
	var items []Item
	next := ""
	for range pages {
		out, err := api.ListObjectsV2(ctx, in)
		if err != nil {
			return nil, listRefused(err, "nội dung bucket "+bucket, "s3:ListBucket", req.Setting["profile"])
		}
		for _, p := range out.CommonPrefixes {
			full := aws.ToString(p.Prefix)
			name := strings.TrimPrefix(full, prefix)
			if matches(name, query) {
				items = append(items, Item{Title: name, Path: "s3://" + bucket + "/" + full, Detail: "Thư mục", SuggestedName: name, Open: true, Select: true})
			}
		}
		for _, o := range out.Contents {
			full := aws.ToString(o.Key)
			name := strings.TrimPrefix(full, prefix)
			if full == prefix || !matches(name, query) {
				continue
			}
			detail := size(aws.ToInt64(o.Size))
			if o.LastModified != nil {
				detail += " · " + o.LastModified.Local().Format("2006-01-02 15:04")
			}
			items = append(items, Item{Title: name, Path: "s3://" + bucket + "/" + full, Detail: detail, SuggestedName: parent + "/" + name, Select: true})
		}
		next = aws.ToString(out.NextContinuationToken)
		if next == "" || len(items) >= browsePage {
			break
		}
		in.ContinuationToken = &next
	}
	return browseView(root+prefix, crumbs, items, next), nil
}

// browseBuckets: S3 trả cả danh sách một lần, nên lọc và chia trang tại chỗ.
func browseBuckets(ctx context.Context, api s3API, profile, query, cursor string) (*View, error) {
	var found []Item
	in := &s3.ListBucketsInput{}
	for {
		out, err := api.ListBuckets(ctx, in)
		if err != nil {
			return nil, listRefused(err, "bucket", "s3:ListAllMyBuckets", profile)
		}
		for _, b := range out.Buckets {
			name := aws.ToString(b.Name)
			if !matches(name, query) {
				continue
			}
			found = append(found, Item{Title: name, Path: "s3://" + name + "/", Detail: "Bucket", SuggestedName: name, Open: true, Select: true})
		}
		if aws.ToString(out.ContinuationToken) == "" {
			break
		}
		in.ContinuationToken = out.ContinuationToken
	}
	start, _ := strconv.Atoi(cursor)
	start = max(0, min(start, len(found)))
	end := min(start+browsePage, len(found))
	next := ""
	if end < len(found) {
		next = strconv.Itoa(end)
	}
	return browseView("", []Crumb{{"S3", ""}}, found[start:end], next), nil
}

func size(n int64) string {
	switch {
	case n < 1<<10:
		return fmt.Sprintf("%d B", n)
	case n < 1<<20:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
}

func browseCodeCommit(ctx context.Context, api codeCommitAPI, req Request) (*View, error) {
	path, query, cursor := req.Params["path"], req.Params["query"], req.Params["cursor"]
	profile := req.Setting["profile"]
	if path == "" || path == "codecommit://" {
		return browseRepos(ctx, api, profile, query, cursor)
	}
	repo, _, ok := parseRepo(path)
	if !ok {
		return nil, badRequest("Đường dẫn CodeCommit có dạng codecommit://ten-repo.")
	}
	info, err := api.GetRepository(ctx, &codecommit.GetRepositoryInput{RepositoryName: &repo})
	if err != nil {
		return nil, listRefused(err, "nhánh của "+repo, "codecommit:GetRepository", profile)
	}
	main := aws.ToString(info.RepositoryMetadata.DefaultBranch)
	branch := func(name, detail string) Item {
		return Item{Title: name, Path: repoPath(repo, name), Detail: detail, SuggestedName: repo + " · " + name, Select: true}
	}
	var items []Item
	// Nhánh mặc định đứng đầu trang đầu, các trang sau không lặp lại.
	if cursor == "" && main != "" && matches(main, query) {
		items = append(items, branch(main, "Nhánh mặc định"))
	}
	in := &codecommit.ListBranchesInput{RepositoryName: &repo}
	if cursor != "" {
		in.NextToken = &cursor
	}
	next := ""
	for range filterPages {
		out, err := api.ListBranches(ctx, in)
		if err != nil {
			return nil, listRefused(err, "nhánh của "+repo, "codecommit:ListBranches", profile)
		}
		for _, name := range out.Branches {
			if name != main && matches(name, query) {
				items = append(items, branch(name, ""))
			}
		}
		next = aws.ToString(out.NextToken)
		if next == "" || len(items) > 0 {
			break
		}
		in.NextToken = out.NextToken
	}
	return browseView("codecommit://"+repo, []Crumb{{"CodeCommit", ""}, {repo, "codecommit://" + repo}}, items, next), nil
}

func browseRepos(ctx context.Context, api codeCommitAPI, profile, query, cursor string) (*View, error) {
	in := &codecommit.ListRepositoriesInput{SortBy: types.SortByEnumRepositoryName}
	if cursor != "" {
		in.NextToken = &cursor
	}
	var names []string
	next := ""
	for range filterPages {
		out, err := api.ListRepositories(ctx, in)
		if err != nil {
			return nil, listRefused(err, "repository", "codecommit:ListRepositories", profile)
		}
		for _, r := range out.Repositories {
			if name := aws.ToString(r.RepositoryName); matches(name, query) {
				names = append(names, name)
			}
		}
		next = aws.ToString(out.NextToken)
		if next == "" || len(names) > 0 {
			break
		}
		in.NextToken = out.NextToken
	}
	slices.Sort(names)
	items := make([]Item, len(names))
	for i, name := range names {
		items[i] = Item{Title: name, Path: "codecommit://" + name, SuggestedName: name, Open: true, Select: true}
	}
	return browseView("", []Crumb{{"CodeCommit", ""}}, items, next), nil
}

// detect điền account id và region từ profile. Lấy được cái nào trả cái đó.
func detect(ctx context.Context, region string, c clients) (*View, error) {
	values := map[string]string{}
	if region != "" {
		values["region"] = region
	}
	account, err := c.account(ctx)
	if err != nil {
		if len(values) == 0 {
			return nil, err
		}
		return &View{Kind: "values", Values: values}, nil
	}
	values["account_id"] = account
	return &View{Kind: "values", Values: values}, nil
}
