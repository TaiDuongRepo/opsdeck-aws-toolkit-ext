package main

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

const (
	recentAction = "s3.recent"
	// S3 chỉ liệt kê theo tên, muốn biết file nào mới phải đọc hết. Quá mức này thì dừng và nói ra.
	maxRecentPages = 10
	maxRecent      = 50
)

// recentRecords là file vừa đổi trong bucket hoặc thư mục, kể cả thư mục con, mới nhất trước.
func recentRecords(ctx context.Context, c clients, req Request) (*View, error) {
	ctx, cancel := context.WithTimeout(ctx, sourceTimeout)
	defer cancel()
	bucket, prefix, err := s3Target(req)
	if err != nil {
		return nil, err
	}
	if bucket == "" {
		return nil, badRequest("Đường dẫn cần có tên bucket, ví dụ s3://ten-bucket/thu-muc/.")
	}
	region := bucketRegion(ctx, c.s3(""), bucket)
	api := c.s3(region)
	if region == "" {
		region = c.region
	}
	var all []types.Object
	seen, token, pages := 0, "", 0
	for ; pages < maxRecentPages; pages++ {
		in := &s3.ListObjectsV2Input{Bucket: &bucket, Prefix: &prefix}
		if token != "" {
			in.ContinuationToken = &token
		}
		out, err := api.ListObjectsV2(ctx, in)
		if err != nil {
			return nil, err
		}
		seen += len(out.Contents)
		for _, o := range out.Contents {
			if inFolder(aws.ToString(o.Key), prefix) {
				all = append(all, o)
			}
		}
		if token = aws.ToString(out.NextContinuationToken); token == "" {
			break
		}
	}
	slices.SortStableFunc(all, func(a, b types.Object) int {
		return aws.ToTime(b.LastModified).Compare(aws.ToTime(a.LastModified))
	})
	view := &View{Kind: "records", Records: []Record{}, More: len(all) > maxRecent || token != ""}
	if token != "" {
		view.Note = fmt.Sprintf("s3://%s/%s có nhiều hơn %d file. Chỉ xem được chừng đó file đầu theo tên, nên có thể sót file mới hơn. Hãy chọn thư mục nhỏ hơn.", bucket, prefix, seen)
	}
	folder := prefix[:strings.LastIndex(prefix, "/")+1]
	for _, o := range all[:min(len(all), maxRecent)] {
		key := aws.ToString(o.Key)
		r := Record{
			ID: key, Title: strings.TrimPrefix(key, folder), Repo: bucket, Note: size(aws.ToInt64(o.Size)),
			URL: objectURL(region, bucket, key),
		}
		if o.LastModified != nil {
			r.At = o.LastModified.Unix()
		}
		view.Records = append(view.Records, r)
	}
	return view, nil
}

// inFolder bỏ dấu thư mục rỗng, và file chỉ trùng phần đầu tên: "a/bc.txt" không thuộc "a/b".
func inFolder(key, prefix string) bool {
	if strings.HasSuffix(key, "/") {
		return false
	}
	return prefix == "" || strings.HasSuffix(prefix, "/") || key == prefix || strings.HasPrefix(key, prefix+"/")
}

// objectURL là trang của object trên S3 Console.
func objectURL(region, bucket, key string) string {
	r := url.QueryEscape(region)
	return fmt.Sprintf("https://%s.%s/s3/object/%s?region=%s&prefix=%s", r, consoleDomain(region), url.PathEscape(bucket), r, url.QueryEscape(key))
}
