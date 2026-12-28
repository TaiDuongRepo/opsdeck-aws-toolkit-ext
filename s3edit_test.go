package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

type editS3 struct {
	fakeS3
	old        s3.GetObjectOutput
	grants     []s3types.Grant
	tagErr     error
	getErr     error
	aclErr     error
	putErr     error
	versioning s3types.BucketVersioningStatus
	put        *s3.PutObjectInput
	written    string
}

func httpError(status int) error {
	code := http.StatusText(status)
	if status == http.StatusForbidden {
		code = "AccessDenied"
	}
	return &awshttp.ResponseError{ResponseError: &smithyhttp.ResponseError{
		Response: &smithyhttp.Response{Response: &http.Response{StatusCode: status, Header: http.Header{}}},
		Err:      &smithy.GenericAPIError{Code: code},
	}}
}

func (f *editS3) GetObject(_ context.Context, in *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	if in.IfMatch != nil && *in.IfMatch != `"v1"` {
		return nil, httpError(http.StatusPreconditionFailed)
	}
	out := f.old
	out.ETag = aws.String(`"v1"`)
	out.Body = io.NopCloser(strings.NewReader(f.body))
	return &out, nil
}

func (f *editS3) GetObjectAcl(context.Context, *s3.GetObjectAclInput, ...func(*s3.Options)) (*s3.GetObjectAclOutput, error) {
	return &s3.GetObjectAclOutput{Owner: &s3types.Owner{ID: aws.String("owner")}, Grants: f.grants}, f.aclErr
}

func (f *editS3) GetObjectTagging(context.Context, *s3.GetObjectTaggingInput, ...func(*s3.Options)) (*s3.GetObjectTaggingOutput, error) {
	return &s3.GetObjectTaggingOutput{TagSet: []s3types.Tag{{Key: aws.String("team"), Value: aws.String("a b&c")}}}, f.tagErr
}

func (f *editS3) GetBucketVersioning(context.Context, *s3.GetBucketVersioningInput, ...func(*s3.Options)) (*s3.GetBucketVersioningOutput, error) {
	return &s3.GetBucketVersioningOutput{Status: f.versioning}, nil
}

func (f *editS3) PutObject(_ context.Context, in *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	body, _ := io.ReadAll(in.Body)
	f.put, f.written = in, string(body)
	if f.putErr != nil {
		return nil, f.putErr
	}
	return &s3.PutObjectOutput{VersionId: aws.String("new-id")}, nil
}

func edit(t *testing.T, f *editS3, action, key, stdin string) Response {
	t.Helper()
	awsFiles(t)
	arg := fmt.Sprintf(`{"protocol":1,"action":%q,"setting":{"profile":"demo"},"item":{"path":"s3://bucket/%s"}}`, action, key)
	view, err := run(context.Background(), arg, strings.NewReader(stdin), func(context.Context, string, string) (clients, error) {
		return clients{s3: func(string) s3API { return f }}, nil
	})
	return respond(view, err, arg)
}

func input(text, version string) string {
	out, _ := json.Marshal(map[string]string{"text": text, "version": version})
	return string(out)
}

func TestOpenEditor(t *testing.T) {
	f := &editS3{fakeS3: fakeS3{body: "a: 1\n"}}
	v := edit(t, f, "s3.open", "app.yml", "").View
	if v.Kind != "editor" || v.Text != "a: 1\n" || v.Version != `"v1"` || v.SaveAction != "s3.save" || !strings.Contains(v.Note, "KHÔNG") {
		t.Errorf("%+v", v)
	}
	for _, body := range []string{"\x00\x01", "\xff\xfe", strings.Repeat("x", maxPreview+1)} {
		if v := edit(t, &editS3{fakeS3: fakeS3{body: body}}, "s3.open", "x", "").View; v.Kind != "text" || v.Version != "" {
			t.Errorf("không được mở sửa: %s %s", v.Kind, v.Text)
		}
	}
}

func TestSaveKeepsProperties(t *testing.T) {
	f := &editS3{fakeS3: fakeS3{body: "a: 1\n"}, versioning: s3types.BucketVersioningStatusEnabled,
		grants: []s3types.Grant{{Permission: s3types.PermissionFullControl, Grantee: &s3types.Grantee{ID: aws.String("owner")}}},
		old: s3.GetObjectOutput{
			ContentType: aws.String("application/yaml"), CacheControl: aws.String("no-cache"), Metadata: map[string]string{"by": "ci"},
			StorageClass: s3types.StorageClassStandardIa, ServerSideEncryption: s3types.ServerSideEncryptionAwsKms,
			SSEKMSKeyId: aws.String("kms-key"), BucketKeyEnabled: aws.Bool(true), VersionId: aws.String("old-id"),
			ExpiresString: aws.String("Wed, 21 Oct 2037 07:28:00 GMT"),
		}}
	r := edit(t, f, "s3.save", "app.yml", input("a: 2\r\n", `"v1"`))
	if !r.OK {
		t.Fatalf("%+v", r.Error)
	}
	p := f.put
	if f.written != "a: 2\n" || *p.IfMatch != `"v1"` || *p.ContentType != "application/yaml" || *p.CacheControl != "no-cache" || p.Metadata["by"] != "ci" ||
		p.StorageClass != s3types.StorageClassStandardIa || p.ServerSideEncryption != s3types.ServerSideEncryptionAwsKms || *p.SSEKMSKeyId != "kms-key" ||
		!*p.BucketKeyEnabled || p.Expires == nil || *p.Tagging != "team=a+b%26c" {
		t.Errorf("%q %+v", f.written, p)
	}
	out := fmt.Sprint(r.View.Fields)
	for _, want := range []string{"new-id", "old-id", "vẫn còn"} {
		if !strings.Contains(out, want) {
			t.Errorf("thiếu %s: %s", want, out)
		}
	}
}

func TestSaveRefuses(t *testing.T) {
	const secret = "noi-dung-rieng"
	public := []s3types.Grant{{Permission: s3types.PermissionRead, Grantee: &s3types.Grantee{URI: aws.String("all-users")}}}
	for _, tc := range []struct {
		name, key, stdin, code string
		f                      editS3
		wrote                  bool
	}{
		{name: "ETag cũ", stdin: input("b", `"v0"`), code: "conflict"},
		{name: "đổi lúc đang ghi", stdin: input("b", `"v1"`), code: "conflict", f: editS3{putErr: httpError(412)}, wrote: true},
		{name: "bị xóa lúc đang ghi", stdin: input("b", `"v1"`), code: "conflict", f: editS3{putErr: httpError(404)}, wrote: true},
		{name: "không có quyền ghi", stdin: input("b", `"v1"`), code: "denied", f: editS3{putErr: httpError(403)}, wrote: true},
		{name: "mất mạng", stdin: input("b", `"v1"`), code: "failed", f: editS3{putErr: errors.New("reset")}, wrote: true},
		{name: "không đọc được tag", stdin: input("b", `"v1"`), code: "denied", f: editS3{tagErr: httpError(403)}},
		{name: "ACL công khai", stdin: input("b", `"v1"`), code: "failed", f: editS3{grants: public}},
		{name: "Object Lock", stdin: input("b", `"v1"`), code: "failed", f: editS3{old: s3.GetObjectOutput{ObjectLockMode: s3types.ObjectLockModeGovernance}}},
		{name: "JSON sai", key: "a.json", stdin: input("{\n"+secret, `"v1"`), code: "invalid"},
		{name: "YAML sai", key: "a.yml", stdin: input("a: *"+secret, `"v1"`), code: "invalid"},
		{name: "nhị phân", stdin: input("a\x00", `"v1"`), code: "invalid"},
		{name: "quá lớn", stdin: input(strings.Repeat("x", maxPreview+1), `"v1"`), code: "invalid"},
		{name: "thiếu version", stdin: input("b", ""), code: "invalid"},
		{name: "stdin hỏng", stdin: secret, code: "invalid"},
		{name: "thư mục", key: "dir/", stdin: input("b", `"v1"`), code: "invalid"},
	} {
		f, key := tc.f, tc.key
		f.body = "a"
		if key == "" {
			key = "a.txt"
		}
		r := edit(t, &f, "s3.save", key, tc.stdin)
		if r.OK || r.Error.Code != tc.code {
			t.Errorf("%s: %+v", tc.name, r.Error)
			continue
		}
		if (f.put != nil) != tc.wrote {
			t.Errorf("%s: ghi = %v", tc.name, f.put != nil)
		}
		if strings.Contains(r.Error.Message, secret) {
			t.Errorf("%s: lỗi chép nội dung: %s", tc.name, r.Error.Message)
		}
	}
	// Nội dung không đổi thì không ghi.
	f := &editS3{fakeS3: fakeS3{body: "a"}}
	if r := edit(t, f, "s3.save", "a.txt", input("a", `"v1"`)); !r.OK || f.put != nil {
		t.Errorf("%+v", r)
	}
}

// Câu báo lỗi người dùng đọc: nói bị từ chối ở đâu, không chép lỗi SDK hay nội dung file.
func TestSaveMessages(t *testing.T) {
	const tail = "; cũng có thể do bucket policy hoặc khóa KMS chặn."
	for _, tc := range []struct {
		f    editS3
		want string
	}{
		{editS3{putErr: httpError(412)}, "File trên S3 đã đổi hoặc bị xóa sau khi bạn mở. Chưa ghi gì."},
		{editS3{putErr: httpError(403)}, "Chưa ghi gì: S3 từ chối ghi file (PutObject). Hãy kiểm tra quyền s3:PutObject, s3:PutObjectTagging và kms:GenerateDataKey" + tail},
		{editS3{getErr: httpError(403)}, "Chưa ghi gì: S3 từ chối đọc file trước khi ghi (GetObject). Hãy kiểm tra quyền s3:GetObject và kms:Decrypt" + tail},
		{editS3{aclErr: httpError(403)}, "Chưa ghi gì: S3 từ chối đọc ACL của file cũ (GetObjectAcl), nên không giữ được ACL. Hãy kiểm tra quyền s3:GetObjectAcl" + tail},
		{editS3{tagErr: httpError(403)}, "Chưa ghi gì: S3 từ chối đọc tag của file cũ (GetObjectTagging), nên không giữ được tag. Hãy kiểm tra quyền s3:GetObjectTagging (và s3:GetObjectVersionTagging nếu bucket có versioning)" + tail},
	} {
		tc.f.body = "a"
		r := edit(t, &tc.f, "s3.save", "a.txt", input("noi-dung-rieng", `"v1"`))
		if r.OK || r.Error.Message != tc.want {
			t.Errorf("got %+v\nwant %s", r.Error, tc.want)
		}
	}
}
