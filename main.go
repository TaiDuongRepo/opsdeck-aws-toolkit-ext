// opsdeck-aws là extension của OpsDeck: xem Amazon S3 và CodeCommit.
// Chỉ đọc, trừ s3.save (lưu một file văn bản đã mở).
//
// OpsDeck chạy `opsdeck-aws '<json>'`; chương trình in đúng một JSON ra stdout.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/codecommit"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/sts"
)

// OpsDeck dừng extension sau 30 giây; dừng sớm hơn để còn trả lỗi rõ ràng.
const timeout = 25 * time.Second

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	arg := ""
	if len(os.Args) == 2 {
		arg = os.Args[1]
	}
	view, err := run(ctx, arg, os.Stdin, connect)
	if err := json.NewEncoder(os.Stdout).Encode(respond(view, err, arg)); err != nil {
		fmt.Fprintln(os.Stderr, "opsdeck-aws:", err)
		os.Exit(1)
	}
}

// clients là các dịch vụ AWS một request dùng tới; test thay bằng bản giả.
type clients struct {
	s3 func(region string) s3API
	cc codeCommitAPI
	// region thật sự đang dùng, để dựng link AWS Console.
	region string
	// account trả account id của profile.
	account func(context.Context) (string, error)
}

type connector func(ctx context.Context, profile, region string) (clients, error)

func connect(ctx context.Context, profile, region string) (clients, error) {
	opts := []func(*config.LoadOptions) error{config.WithSharedConfigProfile(profile)}
	if region != "" {
		opts = append(opts, config.WithRegion(region))
	}
	cfg, err := config.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return clients{}, err
	}
	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}
	return clients{
		s3: func(region string) s3API {
			return s3.NewFromConfig(cfg, func(o *s3.Options) {
				if region != "" {
					o.Region = region
				}
				// Endpoint tự đặt (MinIO, bản giả) dùng địa chỉ kiểu /bucket/key.
				o.UsePathStyle = os.Getenv("AWS_ENDPOINT_URL") != "" || os.Getenv("AWS_ENDPOINT_URL_S3") != ""
			})
		},
		cc:     codecommit.NewFromConfig(cfg),
		region: cfg.Region,
		account: func(ctx context.Context) (string, error) {
			out, err := sts.NewFromConfig(cfg).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
			if err != nil {
				return "", err
			}
			return aws.ToString(out.Account), nil
		},
	}, nil
}

func run(ctx context.Context, arg string, stdin io.Reader, dial connector) (*View, error) {
	var req Request
	if err := json.Unmarshal([]byte(arg), &req); err != nil {
		return nil, badRequest("Cần một tham số là JSON của OpsDeck.")
	}
	if req.Protocol != protocolVersion {
		return nil, badRequest(fmt.Sprintf("Chỉ hỗ trợ protocol %d.", protocolVersion))
	}
	// Liệt kê profile chạy trước khi có setting, và không gọi AWS.
	if req.Action == "aws.profiles" {
		return profileOptions()
	}
	profile := req.Setting["profile"]
	if profile == "" {
		return nil, badRequest("Setting chưa có profile AWS.")
	}
	found, err := loadProfiles()
	if err != nil {
		return nil, err
	}
	known := found[profile]
	if known == nil {
		return nil, &Error{Code: "no_profile", Message: "Không có profile " + profile + " trong cấu hình AWS CLI của máy."}
	}
	// Region của profile đứng trên AWS_REGION trong môi trường; region trong setting đứng trên cả hai.
	region := req.Setting["region"]
	if region == "" {
		region = known.region
	}
	// Dò giá trị chạy trước khi kiểm account id: người dùng có thể đang đổi profile.
	if req.Action == "aws.detect" {
		ctx, cancel := context.WithTimeout(ctx, browseTimeout)
		defer cancel()
		c, err := dial(ctx, profile, known.region)
		if err != nil {
			return nil, err
		}
		return detect(ctx, known.region, c)
	}
	if strings.HasSuffix(req.Action, ".browse") {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, browseTimeout)
		defer cancel()
	}
	c, err := dial(ctx, profile, region)
	if err != nil {
		return nil, err
	}
	// Có ghi account id thì profile phải đúng account đó, để không xem nhầm môi trường.
	if want := req.Setting["account_id"]; want != "" {
		got, err := c.account(ctx)
		if err != nil {
			return nil, err
		}
		if got != want {
			return nil, &Error{Code: "account_mismatch", Message: fmt.Sprintf("Profile %s thuộc account %s, không phải %s như trong setting.", profile, got, want)}
		}
	}

	switch {
	case req.Action == "s3.open":
		return openS3(ctx, c, req)
	case req.Action == saveAction:
		return saveObject(ctx, c, req, stdin)
	case req.Action == recentAction:
		return recentRecords(ctx, c, req)
	case req.Action == "s3.browse":
		return browseS3(ctx, c, req)
	case req.Action == "codecommit.browse":
		return browseCodeCommit(ctx, c.cc, req)
	case strings.HasPrefix(req.Action, "codecommit."):
		repo, ref, ok := parseRepo(req.Item.Path)
		if !ok {
			return nil, badRequest("Đường dẫn CodeCommit có dạng codecommit://ten-repo.")
		}
		if isSource(req.Action) {
			return readSource(ctx, c.cc, c.region, repo, ref, req.Action, stdin)
		}
		return openCodeCommit(ctx, c.cc, repo, ref, req)
	}
	return nil, badRequest("Không có action " + req.Action + ".")
}

func respond(view *View, err error, arg string) Response {
	if err == nil {
		return Response{OK: true, View: view}
	}
	var req Request
	_ = json.Unmarshal([]byte(arg), &req)
	var known *Error
	if !errors.As(err, &known) {
		known = explain(err, req.Setting["profile"])
	}
	// Lưu file chỉ có bốn mã lỗi theo hợp đồng với OpsDeck.
	if req.Action == saveAction {
		switch known.Code {
		case "conflict", "denied", "invalid", "failed":
		default:
			known = &Error{Code: "failed", Message: known.Message}
		}
	}
	return Response{Error: known}
}

// offline là chưa nối được tới máy nào, kể cả khi đang làm mới phiên SSO.
func offline(err error) bool {
	var dns *net.DNSError
	var op *net.OpError
	return errors.As(err, &dns) || (errors.As(err, &op) && op.Op == "dial")
}

// explain đổi lỗi AWS thành câu nói được phải làm gì.
func explain(err error, name string) *Error {
	msg := err.Error()
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return &Error{Code: "timeout", Message: "AWS không trả lời kịp. Kiểm tra mạng hoặc VPN rồi thử lại."}
	case offline(err):
		return &Error{Code: "network", Message: "Không nối được tới AWS. Kiểm tra mạng hoặc VPN."}
	case errorCode(err) == "BranchDoesNotExistException":
		return &Error{Code: "not_found", Message: "Không còn nhánh này trong repository."}
	case errorCode(err) == "RepositoryDoesNotExistException":
		return &Error{Code: "not_found", Message: "Không có repository này ở region đang dùng của profile " + name + "."}
	case denied(err):
		return &Error{Code: "denied", Message: "Profile " + name + " không đủ quyền: " + msg}
	}
	low := strings.ToLower(msg)
	expired := strings.Contains(low, "sso") || strings.Contains(low, "expired") || strings.Contains(low, "credential")
	if !expired {
		return &Error{Code: "aws_error", Message: msg}
	}
	found, _ := loadProfiles()
	if p := found[name]; p != nil && p.sso {
		return &Error{Code: "auth", Message: fmt.Sprintf("Phiên SSO đã hết hạn hoặc chưa đăng nhập. Chạy: aws sso login --profile %s", name)}
	}
	// Profile dùng role có thể dựa trên một profile SSO khác.
	return &Error{Code: "auth", Message: fmt.Sprintf("Không lấy được credential của profile %s (nếu nó dùng SSO: aws sso login --profile %s). Chi tiết: %s", name, name, msg)}
}
