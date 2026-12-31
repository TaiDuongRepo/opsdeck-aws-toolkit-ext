# OpsDeck AWS Toolkit

Extension cho OpsDeck (Blood) để xem Amazon S3 và CodeCommit. **Chỉ đọc, trừ một việc: sửa file văn bản trên S3.** Là chương trình Go riêng: OpsDeck gọi nó, nhận JSON và tự vẽ.

## Cài

1. Trong OpsDeck, cài extension bằng link `https://github.com/TaiDuongRepo/opsdeck-aws-toolkit-ext.git` (hoặc thêm thư mục đã clone sẵn), rồi bấm đồng ý. OpsDeck tự build bằng lệnh `build` trong `opsdeck.json` (cần `mise`).
2. Trong project, thêm setting **AWS**: chọn profile (lấy từ cấu hình AWS CLI trên máy), và tùy chọn account ID, region. Bỏ trống region thì dùng region của profile. Có account ID thì extension từ chối profile thuộc account khác.
3. Thêm dòng bằng cách chọn **S3** hoặc **CodeCommit** rồi chọn từ danh sách, hoặc gõ đường dẫn: `s3://bucket/thu-muc/`, `codecommit://ten-repo`, `codecommit://ten-repo?ref=ten-nhanh`.

Profile SSO thì đăng nhập trước: `aws sso login --profile <profile>`.

## Xem được gì

| Nút | Nội dung |
|---|---|
| Xem S3 | Bucket, thư mục (500 mục một trang), file text tối đa 256 KB (mở ra sửa được). `s3://` để xem mọi bucket |
| Trạng thái | Hiện ngay dưới dòng repo: nhánh mặc định, commit mới nhất, số PR đang mở, gộp được hay xung đột (10 PR đầu) |
| Changes | File mà commit mới nhất của nhánh mặc định đã đổi, mở được diff |
| Pull request | 30 PR đang mở; chi tiết, file đổi và diff |

## Nguồn dữ liệu cho panel

OpsDeck có panel ở màn Everything thì tự gọi các nguồn chỉ đọc này cho mỗi repo CodeCommit và mỗi đường dẫn S3 đã khai. Bản OpsDeck cũ bỏ qua chúng.

| Nguồn | Nội dung | Quyền |
|---|---|---|
| `codecommit.pulls` | PR đang mở (30 PR đầu), kèm link AWS Console. Đường dẫn có `?ref=` thì chỉ PR gộp vào nhánh đó | `codecommit:ListPullRequests`, `codecommit:GetPullRequest` |
| `codecommit.head` | Commit mới nhất của `?ref=`, hoặc của nhánh mặc định | `codecommit:GetRepository`, `codecommit:GetBranch`, `codecommit:GetCommit` |
| `codecommit.branches` | Nhánh mới thấy trong 30 ngày qua, kèm commit cuối của nhánh (30 nhánh). Cần OpsDeck có giữ trạng thái cho nguồn (`state`) | `codecommit:ListBranches`, `codecommit:GetBranch`, `codecommit:BatchGetCommits` |
| `codecommit.commits` | 10 commit mới nhất của mọi nhánh, hoặc chỉ của `?ref=` | `codecommit:GetRepository`, `codecommit:ListBranches`, `codecommit:GetBranch`, `codecommit:BatchGetCommits` |
| `s3.recent` | File vừa đổi trong bucket hoặc thư mục, kể cả thư mục con, mới nhất trước (50 file). S3 chỉ liệt kê theo tên nên phải đọc cả danh sách: quá 10.000 file thì dừng và báo là có thể sót | `s3:ListBucket` |

CodeCommit không cho biết ngày tạo nhánh. Nguồn `codecommit.branches` so danh sách nhánh với lần đọc trước, nên giờ của nhánh là lúc OpsDeck thấy nó lần đầu. Lần đọc đầu tiên chỉ ghi lại các nhánh đang có, không coi nhánh nào là mới.

Repo lớn thì đọc bớt và nói rõ trên màn hình: quá 30 nhánh thì `codecommit.commits` chỉ xem nhánh mặc định, vì mỗi nhánh tốn một lời gọi (muốn xem nhánh khác thì khai thêm mục có `?ref=`); quá 5.000 nhánh thì không theo dõi được nhánh mới.

Bấm vào một nhánh hay commit trên panel thì mở **Changes** của commit đó, cần thêm `codecommit:GetCommit`, `codecommit:GetDifferences` và `codecommit:GetBlob`.

Link PR mở AWS Console bằng phiên đăng nhập của trình duyệt, không phải profile trong setting.

## Chọn thay vì gõ

Cần OpsDeck hỗ trợ chọn tài nguyên; bản cũ hơn vẫn cài được và nhập tay như trước.

- Account ID và region được dò từ profile.
- S3: bucket, rồi thư mục và file. Cả ba đều chọn được.
- CodeCommit: repository, rồi nhánh (nhánh mặc định đứng đầu). Chọn nhánh thì Trạng thái và Changes theo nhánh đó, Pull request chỉ hiện PR gộp vào nhánh đó (lọc trong 100 PR đầu).
- Ô lọc tìm theo một phần tên, không phân biệt hoa thường. Với thư mục lớn, mỗi lần đọc tối đa 4.000 mục rồi cho xem tiếp.

| Quyền | Dùng để |
|---|---|
| `s3:ListAllMyBuckets` | Liệt kê bucket |
| `s3:ListBucket` | Liệt kê thư mục và file |
| `codecommit:ListRepositories` | Liệt kê repository |
| `codecommit:GetRepository`, `codecommit:ListBranches` | Liệt kê nhánh |

Thiếu quyền nào thì OpsDeck báo quyền đó, và vẫn gõ tay được.

## Sửa file trên S3

Cần OpsDeck hỗ trợ view `editor`. Profile trỏ tới đâu thì ghi vào đó, kể cả production: muốn chắc chắn không ghi được thì dùng profile không có quyền `s3:PutObject`.

- Chỉ sửa file văn bản UTF-8 có sẵn, tối đa 256 KB. Không tạo, xóa hay đổi tên.
- Ghi bằng `If-Match` với ETag lúc mở. File đã bị người khác sửa thì báo xung đột, không ghi đè.
- Giữ Content-Type và các header nội dung, metadata, storage class, tag, mã hóa (cả khóa KMS), kiểu xuống dòng.
- Không ghi (và nói lý do) nếu không đọc được ACL hay tag, hoặc file có ACL cấp quyền riêng, Object Lock, SSE-C.
- File `.json`, `.yaml`, `.yml` sai cú pháp thì không ghi.
- Bucket không bật versioning thì lưu xong không lấy lại được bản cũ; màn hình sửa có cảnh báo.
- `If-Match` là tính năng của Amazon S3. Endpoint tương thích S3 nào bỏ qua nó thì không phát hiện được xung đột.

Quyền IAM cần thêm ngoài quyền xem:

| Quyền | Dùng để |
|---|---|
| `s3:PutObject` | Ghi file |
| `s3:GetObjectAcl` | Kiểm tra ACL trước khi ghi |
| `s3:GetObjectTagging`, `s3:GetObjectVersionTagging` | Đọc tag để giữ lại |
| `s3:PutObjectTagging` | Ghi lại tag |
| `s3:GetBucketVersioning` | Cảnh báo (thiếu thì vẫn lưu được) |
| `kms:Decrypt`, `kms:GenerateDataKey` | File mã hóa bằng khóa KMS |

## Giao thức

OpsDeck chạy `command` trong `opsdeck.json` với một tham số JSON (`protocol`, `action`, `setting`, `item`, `params`). Chương trình in đúng một JSON ra stdout: `{"ok":true,"view":{...}}` hoặc `{"ok":false,"error":{"code","message"}}`. `view.kind` là `table`, `text`, `diff`, `fields`, `options`, `editor` (`text`, `version`, `save_action`, `note`), `values` (`values`) hoặc `browse` (`path`, `crumbs`, `items`, `next`). Setting khai `detect_action` và `resources[].browse_action`; action chọn nhận `path`, `query`, `cursor` trong `params`. Action ghi khai `write: true`; `s3.save` nhận `{"text","version"}` qua stdin, lỗi có mã `conflict`, `denied`, `invalid` hoặc `failed`. Trường có `options_action` lấy danh sách chọn từ action đó; action có `status: true` được OpsDeck tự gọi cho từng dòng.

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
