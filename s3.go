package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// File lớn hơn mức này không mở, không sửa.
const maxPreview = 256 << 10

const pageSize = 500

type s3API interface {
	ListBuckets(context.Context, *s3.ListBucketsInput, ...func(*s3.Options)) (*s3.ListBucketsOutput, error)
	HeadBucket(context.Context, *s3.HeadBucketInput, ...func(*s3.Options)) (*s3.HeadBucketOutput, error)
	ListObjectsV2(context.Context, *s3.ListObjectsV2Input, ...func(*s3.Options)) (*s3.ListObjectsV2Output, error)
	GetObject(context.Context, *s3.GetObjectInput, ...func(*s3.Options)) (*s3.GetObjectOutput, error)
	GetObjectAcl(context.Context, *s3.GetObjectAclInput, ...func(*s3.Options)) (*s3.GetObjectAclOutput, error)
	GetObjectTagging(context.Context, *s3.GetObjectTaggingInput, ...func(*s3.Options)) (*s3.GetObjectTaggingOutput, error)
	GetBucketVersioning(context.Context, *s3.GetBucketVersioningInput, ...func(*s3.Options)) (*s3.GetBucketVersioningOutput, error)
	PutObject(context.Context, *s3.PutObjectInput, ...func(*s3.Options)) (*s3.PutObjectOutput, error)
}

// s3Target là bucket/key trong params, không có thì theo đường dẫn của dòng.
func s3Target(req Request) (bucket, key string, err error) {
	bucket, key = req.Params["bucket"], req.Params["key"]
	if bucket == "" {
		rest, ok := strings.CutPrefix(req.Item.Path, "s3://")
		if !ok {
			return "", "", badRequest("Đường dẫn S3 bắt đầu bằng s3://.")
		}
		bucket, key, _ = strings.Cut(rest, "/")
	}
	return bucket, key, nil
}

// openS3 mở bucket/prefix/key trong params, không có thì theo đường dẫn của dòng.
// Kết thúc bằng "/" hoặc chỉ có bucket là thư mục, còn lại là object.
func openS3(ctx context.Context, c clients, req Request) (*View, error) {
	bucket, key, err := s3Target(req)
	if err != nil {
		return nil, err
	}
	// params "buckets" để từ một bucket quay ra danh sách.
	if bucket == "" || req.Params["buckets"] != "" {
		return listBuckets(ctx, c.s3(""))
	}
	api := c.s3(bucketRegion(ctx, c.s3(""), bucket))
	if key == "" || strings.HasSuffix(key, "/") {
		return listObjects(ctx, api, bucket, key, req.Params["token"])
	}
	return readObject(ctx, api, bucket, key)
}

// bucketRegion hỏi region của bucket. Rỗng nếu không biết, khi đó dùng region của profile.
func bucketRegion(ctx context.Context, api s3API, bucket string) string {
	out, err := api.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: &bucket})
	if err == nil {
		return aws.ToString(out.BucketRegion)
	}
	var re *awshttp.ResponseError
	if errors.As(err, &re) && re.Response != nil {
		return re.Response.Header.Get("X-Amz-Bucket-Region")
	}
	return ""
}

func s3Row(cells []string, params map[string]string) Row {
	return Row{Cells: cells, Action: "s3.open", Params: params}
}

func listBuckets(ctx context.Context, api s3API) (*View, error) {
	out, err := api.ListBuckets(ctx, &s3.ListBucketsInput{})
	if err != nil {
		return nil, err
	}
	var rows []Row
	for _, b := range out.Buckets {
		name := aws.ToString(b.Name)
		rows = append(rows, s3Row([]string{name}, map[string]string{"bucket": name}))
	}
	return table("Bucket", []string{"Tên"}, rows), nil
}

func listObjects(ctx context.Context, api s3API, bucket, prefix, token string) (*View, error) {
	in := &s3.ListObjectsV2Input{Bucket: &bucket, Prefix: &prefix, Delimiter: aws.String("/"), MaxKeys: aws.Int32(pageSize)}
	if token != "" {
		in.ContinuationToken = &token
	}
	out, err := api.ListObjectsV2(ctx, in)
	if err != nil {
		return nil, err
	}
	var rows []Row
	if prefix == "" {
		rows = append(rows, s3Row([]string{"← Mọi bucket", "", ""}, map[string]string{"buckets": "1"}))
	} else {
		parent := prefix[:strings.LastIndex(strings.TrimSuffix(prefix, "/"), "/")+1]
		rows = append(rows, s3Row([]string{"← Lên", "", ""}, map[string]string{"bucket": bucket, "key": parent}))
	}
	for _, p := range out.CommonPrefixes {
		full := aws.ToString(p.Prefix)
		rows = append(rows, s3Row([]string{strings.TrimPrefix(full, prefix), "", ""}, map[string]string{"bucket": bucket, "key": full}))
	}
	for _, o := range out.Contents {
		full := aws.ToString(o.Key)
		if full == prefix {
			continue
		}
		modified := ""
		if o.LastModified != nil {
			modified = o.LastModified.Local().Format("2006-01-02 15:04")
		}
		rows = append(rows, s3Row([]string{strings.TrimPrefix(full, prefix), fmt.Sprintf("%d", aws.ToInt64(o.Size)), modified}, map[string]string{"bucket": bucket, "key": full}))
	}
	if next := aws.ToString(out.NextContinuationToken); next != "" {
		rows = append(rows, s3Row([]string{"Trang sau →", "", ""}, map[string]string{"bucket": bucket, "key": prefix, "token": next}))
	}
	return table("s3://"+bucket+"/"+prefix, []string{"Tên", "Byte", "Sửa lúc"}, rows), nil
}

func readObject(ctx context.Context, api s3API, bucket, key string) (*View, error) {
	out, err := api.GetObject(ctx, &s3.GetObjectInput{Bucket: &bucket, Key: &key})
	if err != nil {
		return nil, err
	}
	defer out.Body.Close()
	// Đọc dư một byte để biết file có vượt giới hạn không.
	data, err := io.ReadAll(io.LimitReader(out.Body, maxPreview+1))
	if err != nil {
		return nil, err
	}
	title, etag := "s3://"+bucket+"/"+key, aws.ToString(out.ETag)
	if etag == "" || len(data) > maxPreview || !isText(data) {
		return textView(title, preview(data)), nil
	}
	return &View{Kind: "editor", Title: title, Text: string(data), Version: etag, SaveAction: saveAction, Note: versioningNote(ctx, api, bucket)}, nil
}

func isText(data []byte) bool { return utf8.Valid(data) && !bytes.Contains(data, []byte{0}) }

func preview(data []byte) string {
	if len(data) > maxPreview {
		return "File lớn hơn 256 KB, không xem hay sửa ở đây."
	}
	if !isText(data) {
		return "File nhị phân hoặc không phải UTF-8, không xem hay sửa được."
	}
	return string(data)
}
