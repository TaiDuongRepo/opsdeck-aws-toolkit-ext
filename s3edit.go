package main

// Sửa một file văn bản có sẵn trên S3. Đây là chỗ duy nhất extension ghi lên AWS.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"go.yaml.in/yaml/v3"
)

const saveAction = "s3.save"

// Đầu vào stdin của s3.save. Lớn hơn file tối đa vì JSON escape làm chữ dài ra.
const maxInput = 2 << 20

type saveInput struct {
	Text    *string `json:"text"`
	Version string  `json:"version"`
}

func invalid(msg string) error  { return &Error{Code: "invalid", Message: msg} }
func conflict(msg string) error { return &Error{Code: "conflict", Message: msg} }

const changed = "File trên S3 đã đổi hoặc bị xóa sau khi bạn mở. Chưa ghi gì."

// forbidden là lỗi 403 về quyền. Credential sai hay hết hạn có mã riêng, để explain xử lý.
func forbidden(err error) bool { return denied(err) || errorCode(err) == "Forbidden" }

// refused nói thao tác nào bị S3 từ chối mà không chép lỗi SDK. 403 có nhiều nguyên nhân nên chỉ gợi ý chỗ cần kiểm tra.
func refused(operation, check string) error {
	return &Error{Code: "denied", Message: "Chưa ghi gì: S3 từ chối " + operation + ". Hãy kiểm tra quyền " + check + "; cũng có thể do bucket policy hoặc khóa KMS chặn."}
}

// versioningNote nói trước cho người sửa biết có lấy lại được bản cũ không.
func versioningNote(ctx context.Context, api s3API, bucket string) string {
	out, err := api.GetBucketVersioning(ctx, &s3.GetBucketVersioningInput{Bucket: &bucket})
	switch {
	case err != nil:
		return "Không kiểm tra được versioning của bucket: lưu xong có thể KHÔNG lấy lại được bản cũ."
	case out.Status != types.BucketVersioningStatusEnabled:
		return "Bucket không bật versioning: lưu xong KHÔNG lấy lại được bản cũ."
	}
	return "Bucket có bật versioning: bản cũ vẫn còn."
}

// saveObject ghi nội dung mới lên đúng file đã mở, chỉ khi ETag chưa đổi.
func saveObject(ctx context.Context, c clients, req Request, stdin io.Reader) (*View, error) {
	bucket, key, err := s3Target(req)
	if err != nil {
		return nil, err
	}
	if bucket == "" || key == "" || strings.HasSuffix(key, "/") {
		return nil, invalid("Chỉ lưu được vào một file.")
	}
	var in saveInput
	if stdin == nil || json.NewDecoder(io.LimitReader(stdin, maxInput)).Decode(&in) != nil || in.Text == nil {
		return nil, invalid("Không đọc được nội dung cần lưu (stdin phải là JSON có text và version, tối đa 2 MB).")
	}
	if in.Version == "" {
		return nil, invalid("Thiếu version của file đã mở.")
	}
	api := c.s3(bucketRegion(ctx, c.s3(""), bucket))

	// IfMatch ở đây vừa phát hiện xung đột sớm, vừa bảo đảm thuộc tính đọc được là của đúng bản đã mở.
	old, err := api.GetObject(ctx, &s3.GetObjectInput{Bucket: &bucket, Key: &key, IfMatch: &in.Version})
	if err != nil {
		if forbidden(err) {
			return nil, refused("đọc file trước khi ghi (GetObject)", "s3:GetObject và kms:Decrypt")
		}
		return nil, saveError(err)
	}
	defer old.Body.Close()
	before, err := io.ReadAll(io.LimitReader(old.Body, maxPreview+1))
	if err != nil {
		return nil, err
	}
	if len(before) > maxPreview || !isText(before) {
		return nil, invalid("Chỉ sửa được file văn bản UTF-8 tối đa 256 KB.")
	}
	body := []byte(keepLineEndings(string(before), *in.Text))
	if len(body) > maxPreview || !isText(body) {
		return nil, invalid("Nội dung mới phải là văn bản UTF-8 tối đa 256 KB.")
	}
	name := "s3://" + bucket + "/" + key
	if bytes.Equal(before, body) {
		return fieldsView(name, Field{"Kết quả", "Nội dung không đổi, không ghi gì."}), nil
	}
	if err := checkSyntax(key, body); err != nil {
		return nil, err
	}

	put, err := keepProperties(ctx, api, bucket, key, old)
	if err != nil {
		return nil, err
	}
	note := versioningNote(ctx, api, bucket)
	put.Body = bytes.NewReader(body)
	put.IfMatch = &in.Version
	// Không để SDK gửi lại: lần gửi lại sau một lần đã ghi được sẽ báo xung đột sai.
	out, err := api.PutObject(ctx, put, func(o *s3.Options) { o.RetryMaxAttempts = 1 })
	if err != nil {
		var re *awshttp.ResponseError
		if !errors.As(err, &re) {
			return nil, &Error{Code: "failed", Message: "Mất kết nối khi đang ghi, không rõ đã lưu hay chưa. Mở lại file để kiểm tra trước khi lưu tiếp."}
		}
		if forbidden(err) {
			return nil, refused("ghi file (PutObject)", "s3:PutObject, s3:PutObjectTagging và kms:GenerateDataKey")
		}
		return nil, saveError(err)
	}
	fields := []Field{{"Kết quả", "Đã lưu"}, {"Versioning", note}}
	if v := aws.ToString(out.VersionId); v != "" {
		fields = append(fields, Field{"Version mới", v})
	}
	if v := aws.ToString(old.VersionId); v != "" {
		fields = append(fields, Field{"Version cũ", v})
	}
	return fieldsView(name, fields...), nil
}

func saveError(err error) error {
	var re *awshttp.ResponseError
	if errors.As(err, &re) {
		switch re.HTTPStatusCode() {
		case http.StatusPreconditionFailed, http.StatusConflict, http.StatusNotFound:
			return conflict(changed)
		}
	}
	return err
}

// keepProperties dựng PutObject mang theo mọi thuộc tính của bản cũ.
// Thứ gì không đọc được hoặc không ghi lại được thì dừng, không để mất im lặng.
func keepProperties(ctx context.Context, api s3API, bucket, key string, old *s3.GetObjectOutput) (*s3.PutObjectInput, error) {
	stop := func(why string) error {
		return &Error{Code: "failed", Message: "Chưa ghi gì: " + why}
	}
	unreadable := func(what, operation, permission string, err error) error {
		if forbidden(err) {
			return refused("đọc "+what+" của file cũ ("+operation+"), nên không giữ được "+what, permission)
		}
		return stop("không đọc được " + what + " của file cũ: " + err.Error())
	}
	if aws.ToInt32(old.MissingMeta) > 0 {
		return nil, stop("có metadata S3 không trả về được.")
	}
	for _, v := range old.Metadata {
		if strings.Contains(v, "=?") {
			return nil, stop("metadata có ký tự ngoài ASCII, ghi lại sẽ sai.")
		}
	}
	if old.ObjectLockMode != "" || old.ObjectLockLegalHoldStatus == types.ObjectLockLegalHoldStatusOn {
		return nil, stop("file đang có Object Lock, bản mới sẽ không mang theo.")
	}
	if old.SSECustomerAlgorithm != nil {
		return nil, stop("file mã hóa bằng khóa của khách (SSE-C).")
	}

	acl, err := api.GetObjectAcl(ctx, &s3.GetObjectAclInput{Bucket: &bucket, Key: &key})
	if err != nil {
		return nil, unreadable("ACL", "GetObjectAcl", "s3:GetObjectAcl", err)
	}
	for _, g := range acl.Grants {
		if g.Permission != types.PermissionFullControl || g.Grantee == nil || acl.Owner == nil || aws.ToString(g.Grantee.ID) == "" || aws.ToString(g.Grantee.ID) != aws.ToString(acl.Owner.ID) {
			return nil, stop("file có ACL cấp quyền riêng, ghi đè sẽ làm mất.")
		}
	}
	// Luôn hỏi tag: TagCount của GetObject vắng mặt cả khi không có quyền đọc tag.
	tags, err := api.GetObjectTagging(ctx, &s3.GetObjectTaggingInput{Bucket: &bucket, Key: &key, VersionId: old.VersionId})
	if err != nil {
		return nil, unreadable("tag", "GetObjectTagging", "s3:GetObjectTagging (và s3:GetObjectVersionTagging nếu bucket có versioning)", err)
	}

	put := &s3.PutObjectInput{
		Bucket: &bucket, Key: &key,
		ContentType: old.ContentType, ContentDisposition: old.ContentDisposition,
		ContentEncoding: old.ContentEncoding, ContentLanguage: old.ContentLanguage,
		CacheControl: old.CacheControl, Metadata: old.Metadata,
		StorageClass: old.StorageClass, WebsiteRedirectLocation: old.WebsiteRedirectLocation,
		ServerSideEncryption: old.ServerSideEncryption, SSEKMSKeyId: old.SSEKMSKeyId,
		BucketKeyEnabled: old.BucketKeyEnabled,
	}
	if s := aws.ToString(old.ExpiresString); s != "" {
		t, err := http.ParseTime(s)
		if err != nil {
			return nil, stop("header Expires không đúng định dạng.")
		}
		put.Expires = &t
	}
	if len(tags.TagSet) > 0 {
		q := url.Values{}
		for _, t := range tags.TagSet {
			q.Set(aws.ToString(t.Key), aws.ToString(t.Value))
		}
		put.Tagging = aws.String(q.Encode())
	}
	return put, nil
}

// keepLineEndings giữ kiểu xuống dòng của file cũ: ô nhập trên trình duyệt có thể đổi LF thành CRLF.
// File trộn cả hai kiểu thì để nguyên như người dùng gửi.
func keepLineEndings(before, after string) string {
	crlf, lf := strings.Count(before, "\r\n"), strings.Count(before, "\n")
	switch {
	case lf > 0 && crlf == 0:
		return strings.ReplaceAll(after, "\r\n", "\n")
	case lf > 0 && crlf == lf:
		return strings.ReplaceAll(strings.ReplaceAll(after, "\r\n", "\n"), "\n", "\r\n")
	}
	return after
}

var yamlLine = regexp.MustCompile(`line (\d+)`)

// checkSyntax chặn JSON, YAML sai cú pháp. Lỗi chỉ nêu số dòng, không chép nội dung file.
func checkSyntax(key string, body []byte) error {
	body = bytes.TrimPrefix(body, []byte("\ufeff"))
	switch strings.ToLower(path.Ext(key)) {
	case ".json":
		var v json.RawMessage
		if err := json.Unmarshal(body, &v); err != nil {
			line := ""
			var se *json.SyntaxError
			if errors.As(err, &se) {
				line = fmt.Sprintf(" ở dòng %d", 1+bytes.Count(body[:min(int(se.Offset), len(body))], []byte("\n")))
			}
			return invalid("JSON sai cú pháp" + line + ". Chưa ghi gì.")
		}
	case ".yaml", ".yml":
		dec := yaml.NewDecoder(bytes.NewReader(body))
		for {
			var node yaml.Node
			err := dec.Decode(&node)
			if err == io.EOF {
				return nil
			}
			if err != nil {
				line := ""
				if m := yamlLine.FindStringSubmatch(err.Error()); m != nil {
					line = " ở dòng " + m[1]
				}
				return invalid("YAML sai cú pháp" + line + ". Chưa ghi gì.")
			}
		}
	}
	return nil
}
