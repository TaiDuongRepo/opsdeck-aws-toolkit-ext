// opsdeck-aws là extension của OpsDeck: xem Amazon S3 và CodeCommit, chỉ đọc.
//
// OpsDeck chạy `opsdeck-aws '<json>'`; chương trình in đúng một JSON ra stdout.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	view, err := run(ctx, arg, connect)
	if err := json.NewEncoder(os.Stdout).Encode(respond(view, err, arg)); err != nil {
		fmt.Fprintln(os.Stderr, "opsdeck-aws:", err)
		os.Exit(1)
	}
}

// clients là các dịch vụ AWS một request dùng tới; test thay bằng bản giả.
type clients struct {
	s3 func(region string) s3API
	cc codeCommitAPI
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
		cc: codecommit.NewFromConfig(cfg),
		account: func(ctx context.Context) (string, error) {
			out, err := sts.NewFromConfig(cfg).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
			if err != nil {
				return "", err
			}
			return aws.ToString(out.Account), nil
		},
	}, nil
}

func run(ctx context.Context, arg string, dial connector) (*View, error) {
	var req Request
	if err := json.Unmarshal([]byte(arg), &req); err != nil {
		return nil, badRequest("Cần một tham số là JSON của OpsDeck.")
	}
	if req.Protocol != protocolVersion {
		return nil, badRequest(fmt.Sprintf("Chỉ hỗ trợ protocol %d.", protocolVersion))
	}
	profile := req.Setting["profile"]
	if profile == "" {
		return nil, badRequest("Setting chưa có profile AWS.")
	}
	c, err := dial(ctx, profile, req.Setting["region"])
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
	case strings.HasPrefix(req.Action, "codecommit."):
		repo, ok := strings.CutPrefix(req.Item.Path, "codecommit://")
		repo = strings.Trim(repo, "/")
		if !ok || repo == "" || strings.Contains(repo, "/") {
			return nil, badRequest("Đường dẫn CodeCommit có dạng codecommit://ten-repo.")
		}
		return openCodeCommit(ctx, c.cc, repo, req)
	}
	return nil, badRequest("Không có action " + req.Action + ".")
}

func respond(view *View, err error, arg string) Response {
	if err == nil {
		return Response{OK: true, View: view}
	}
	var known *Error
	if errors.As(err, &known) {
		return Response{Error: known}
	}
	var req Request
	_ = json.Unmarshal([]byte(arg), &req)
	msg := err.Error()
	low := strings.ToLower(msg)
	if strings.Contains(low, "sso") || strings.Contains(low, "expired") || strings.Contains(low, "credential") {
		return Response{Error: &Error{Code: "auth", Message: fmt.Sprintf("Chưa đăng nhập hoặc phiên đã hết hạn. Chạy: aws sso login --profile %s. Chi tiết: %s", req.Setting["profile"], msg)}}
	}
	return Response{Error: &Error{Code: "aws_error", Message: msg}}
}
