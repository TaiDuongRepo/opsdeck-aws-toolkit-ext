# OpsDeck AWS Toolkit

Extension cho OpsDeck (Blood): tab **AWS** trong mỗi project để xem Amazon S3 và CodeCommit. **Chỉ đọc.**

- **S3**: xem bucket, thư mục, file text tối đa 256 KB.
- **CodeCommit**: xem repository, nhánh, thư mục, file text tối đa 256 KB.

## Dùng

Trong OpsDeck, mở một project, ở thanh bên phải thêm setting **AWS S3** hoặc **AWS CodeCommit** với tên profile AWS, rồi thêm từng đường dẫn `s3://` hoặc tên repository. Mở tab **AWS**.

Extension gọi AWS CLI v2 trên máy, nên cần có lệnh `aws` trong `PATH`. Profile SSO thì đăng nhập trước bằng `aws sso login --profile <profile>`. Region lấy từ cấu hình của profile.

## An toàn

- Chỉ chạy các lệnh đọc: `list-*`, `get-*`, `head-object`, `s3 cp s3://... -`.
- Profile chỉ lấy từ setting đã lưu, không lấy từ URL.
- Tham số truyền thẳng cho `aws`, không qua shell; giá trị bắt đầu bằng `file://` bị từ chối.
- OpsDeck không có đăng nhập: ai truy cập được cổng của nó trên máy này đều đọc được những gì profile đọc được.

## Phát triển

```bash
mise run test
```

OpsDeck ghim extension theo commit. Sau khi commit ở đây, chạy trong thư mục OpsDeck:

```bash
blood pkg update opsdeck_aws
```
