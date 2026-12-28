# OpsDeck AWS Toolkit

Extension cho OpsDeck (Blood) để xem Amazon S3 và CodeCommit. **Chỉ đọc.** Là chương trình Go riêng: OpsDeck gọi nó, nhận JSON và tự vẽ.

## Cài

1. Trong OpsDeck, cài extension bằng link `https://github.com/TaiDuongRepo/opsdeck-aws-toolkit-ext.git` (hoặc thêm thư mục đã clone sẵn), rồi bấm đồng ý. OpsDeck tự build bằng lệnh `build` trong `opsdeck.json` (cần `mise`).
2. Trong project, thêm setting **AWS**: chọn profile (lấy từ cấu hình AWS CLI trên máy), và tùy chọn account ID, region. Bỏ trống region thì dùng region của profile. Có account ID thì extension từ chối profile thuộc account khác.
3. Thêm từng dòng với đường dẫn `s3://bucket/thu-muc/` hoặc `codecommit://ten-repo`, rồi bấm nút trên dòng.

Profile SSO thì đăng nhập trước: `aws sso login --profile <profile>`.

## Xem được gì

| Nút | Nội dung |
|---|---|
| Xem S3 | Bucket, thư mục (500 mục một trang), file text tối đa 256 KB. `s3://` để xem mọi bucket |
| Trạng thái | Hiện ngay dưới dòng repo: nhánh mặc định, commit mới nhất, số PR đang mở, gộp được hay xung đột (10 PR đầu) |
| Changes | File mà commit mới nhất của nhánh mặc định đã đổi, mở được diff |
| Pull request | 30 PR đang mở; chi tiết, file đổi và diff |

## Giao thức

OpsDeck chạy `command` trong `opsdeck.json` với một tham số JSON (`protocol`, `action`, `setting`, `item`, `params`). Chương trình in đúng một JSON ra stdout: `{"ok":true,"view":{...}}` hoặc `{"ok":false,"error":{"code","message"}}`. `view.kind` là `table`, `text`, `diff`, `fields` hoặc `options`. Trường có `options_action` lấy danh sách chọn từ action đó; action có `status: true` được OpsDeck tự gọi cho từng dòng.

Danh sách profile chỉ gồm tên, account ID và region; khóa và token không được đọc ra.

Action chỉ mở từ một dòng kết quả khai `applies_to: ["row:"]` để OpsDeck không hiện thành nút.

Chạy thử không cần OpsDeck:

```bash
mise run build
```

```bash
./bin/opsdeck-aws '{"protocol":1,"action":"s3.open","setting":{"profile":"demo"},"item":{"name":"x","path":"s3://"}}'
```

## Phát triển

```bash
mise install
mise run test
```

`AWS_ENDPOINT_URL` trỏ extension tới endpoint khác, ví dụ MinIO.
