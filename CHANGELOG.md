# Nhật ký thay đổi

Định dạng theo [Keep a Changelog](https://keepachangelog.com/vi/1.1.0/); phiên bản theo [SemVer](https://semver.org/lang/vi/).
Chính sách tương thích: `docs/compatibility.md` trong `metap-docs`. Mục "Chưa phát hành" gom thay đổi sau bản mới nhất.

## [Chưa phát hành]

## [1.8.1] - 2027-01-02

Không có migration hay biến môi trường mới.

### Sửa

- **Đăng nhập vào workspace đang tạm đóng:** không còn ghi log `ERROR` mỗi lần có người thử, vì đây là chuyện bình thường. Trang đăng nhập nhận `?error=tenant_unavailable` (đã xoá thì `tenant_not_found`) thay cho `sso_failed`.

## [1.8.0] - 2026-12-31

Có một migration nền mới (0113 thêm bảng `meta_user_providers` và cột `nonce` của mã OAuth2): chạy `db-migrate` (hoặc `<service> migrate up`, cả ở database của từng workspace) trước khi khởi động bản mới. Không đặt biến môi trường mới nào thì mọi thứ như trước, trừ giới hạn thư mời của admin một phạm vi (bật sẵn).

### Thêm

- **Một tài khoản cho mọi workspace của một hệ thống:** một dịch vụ metap làm nơi đăng nhập chung (`app.Options.AccountsFor`, cùng `ACCOUNTS_CLIENT_SECRET`), các dịch vụ khác đặt `ACCOUNTS_URL` (và `ACCOUNTS_INTERNAL_URL` nếu gọi nội bộ bằng địa chỉ khác) để gửi người dùng tới đó. Hai bên nói chuyện bằng OpenID Connect: mã dùng một lần sống 60 giây, PKCE, `nonce`, `id_token` ký EdDSA kèm `/.well-known/openid-configuration`. Mã chỉ quay về đúng địa chỉ của một workspace, không qua màn hình đồng ý.
  Workspace tìm người theo tài khoản, lần đầu theo email; không là thành viên thì không vào được; lời mời còn hạn được nhận khi đăng nhập. SSO bắt buộc và MFA bắt buộc của workspace vẫn được giữ.
  Ở workspace, mật khẩu, passkey và quên mật khẩu trả 403 `use_accounts`, trừ khi đặt `ACCOUNTS_KEEP_PASSWORDS=true`.
  `GET /auth/with/accounts/start` không tính vào giới hạn chống dò mật khẩu (`AUTH_RATE_LIMIT_*`), nên cả văn phòng chung một IP mở workspace cùng lúc không bị 429; giới hạn chung (`RATE_LIMIT_*`) vẫn tính.
- **Đăng nhập bằng Google** (`GOOGLE_CLIENT_ID`, `GOOGLE_CLIENT_SECRET`): `GET /auth/with/google/start?next=`. Google tự tìm hoặc tạo tài khoản chỉ khi chính Google giữ hộp thư (gmail.com hoặc Google Workspace); địa chỉ khác phải đăng nhập rồi nối bằng `?link=1`. Yếu tố thứ hai vẫn được hỏi. Địa chỉ callback đăng ký ở Google: `<PUBLIC_APP_URL>/auth/with/google/callback`.
- **`tenancy.MemberDirectory`:** `Options.Lifecycle` nào có thêm hàm này thì nhận cả danh sách thành viên của workspace mỗi khi có thay đổi (job `metap.members`) và mỗi đêm. Chỉ chạy khi có `ACCOUNTS_URL` và `Options.Jobs`.
- **Đăng nhập lại để xác nhận:** người vào từ nơi đăng nhập chung không có mật khẩu ở workspace, nên xoá workspace trả 403 `sign_in_again` tới khi họ đăng nhập lại ở đó (`GET /auth/with/accounts/start?again=1&next=`). Phiên mới dùng được cho việc này trong 10 phút. `id_token` có thêm `auth_time`, và `/oauth/authorize` hiểu `prompt=login`.
- **Giới hạn thư mời của admin một phạm vi:** trong 24 giờ, mỗi admin của một phạm vi (`/admin/scope-members`) gửi tối đa 50 lời mời (`INVITES_PER_ADMIN`) và mỗi địa chỉ nhận tối đa 5 (`INVITES_PER_ADDRESS`). Vượt thì 429 `invite_limit`, không ai được thêm. Admin của cả workspace không bị giới hạn. Không cần migration.

### Sửa

- **Nhiều người đăng nhập cùng lúc làm dịch vụ hết bộ nhớ:** mỗi lần băm hoặc kiểm mật khẩu tốn 19 MB và trước đây chạy song song không giới hạn, nên 20 người cùng lúc đủ làm một container 256 MB bị dừng. Giờ chỉ chạy cùng lúc bằng số CPU (tối đa 8), số còn lại chờ. Tổng thời gian không đổi, vì việc này chỉ tốn CPU.
- **`GET /auth/me`:** người chưa có vai trò nào nhận `roles: []` như contract, thay cho `null` làm trang sập.

## [1.7.0] - 2026-12-30

Có một migration nền mới (0112 thêm bảng `meta_mail`): chạy `db-migrate` (hoặc `<service> migrate up`) trước khi khởi động bản mới.

### Thêm

- **Gửi mail cho người ngoài, `pkg/messaging/outmail` (migration 0112):** sản phẩm gửi bằng `state.Outmail.Send(ctx, outmail.Message{Tenant, To, Subject, Text, Key})` qua đúng máy chủ `SMTP_*` của mail tài khoản; không có `SMTP_HOST` thì tắt. `Key` giữ cho một việc chạy lại không gửi lần hai trong 24 giờ.
  Giới hạn chống lạm dụng, đếm chung cho mọi bản chạy của dịch vụ: 10 mail mỗi địa chỉ mỗi giờ (`MAIL_PER_ADDRESS`), 1.000 mail mỗi tenant (`MAIL_PER_TENANT`) và 10.000 mail cả dịch vụ (`MAIL_PER_DAY`) trong 24 giờ. Vượt thì `outmail.ErrLimit`. Mail tài khoản (mời, đặt lại mật khẩu, ...) không tính vào đây. Địa chỉ nằm trong `meta_mail` tới mail đầu tiên sau 24 giờ, không có trong log.
  Số đo `metap_mail_total{outcome}`, luật cảnh báo `MailFails` và `MailLimit`.
  Không nối được tới máy chủ mail thì job dùng `queue.WaitIfAway` chờ tới một ngày, và lần thử đó không tính vào giới hạn.
- **`tenantctx.OriginAt`:** origin của một địa chỉ của tenant (`https://acme.example.com`), cho chương trình nhận request không qua HTTP của metap.
- **`app.Options.PeopleScopes`:** sản phẩm có nhiều khách hàng trong một workspace nói người gọi được thấy người của những phạm vi nào. Khi đặt, `GET /tenant-users` chỉ trả chính người gọi và những người giữ vai trò trong các phạm vi đó; ai giữ vai trò trên cả workspace vẫn thấy tất cả. Không đặt thì như cũ.

### Sửa

- **Sự kiện không mất khi một máy RabbitMQ chết:** `Publish` giờ đợi RabbitMQ xác nhận đã nhận tin (publisher confirms), tối đa 30 giây. Trước đây gửi xong xuống kết nối là coi như xong, nên outbox đánh dấu `published_at` cho cả những tin chưa tới nơi: thử tắt đột ngột một máy của cụm thì mất 2 trong 1.693 tin, giờ là 0. Tin chuyển sang hàng thử lại cũng đợi xác nhận rồi mới bỏ bản gốc.
  Outbox gửi cả lô rồi đợi một lần (`eventbus.BatchPublisher`), nên lô 100 tin không thành 100 lần chờ. Một tin lỗi vì không biết đã tới hay chưa sẽ được gửi lại với cùng `MessageID`, nên consumer có thể nhận hai lần, như trước nay.
- **SMS không mất khi nhà cung cấp tắt lâu:** lần thử không nối được tới nhà cung cấp không còn tính vào `SMS_PER_NUMBER`, `SMS_PER_TENANT` và `SMS_PER_DAY`. Trước đây job đang chờ dùng hết 5 tin mỗi giờ của số đó rồi bỏ cuộc. Hết giờ khi đang nối cũng được `queue.WaitIfAway` coi là tắt.

## [1.6.0] - 2026-12-27

Tương thích với 1.5.x, không có migration.

### Thêm

- **Admin của một phạm vi tự quản lý người trong phạm vi đó** (`admin` giữ trong một phạm vi, như một account). `GET /admin/scope-members` mở cho họ và trả thêm `grantableRoles`, mỗi người có thêm `status`; `POST /admin/scope-members` gán vai trò theo email, mời nếu người đó chưa có tài khoản; `DELETE /admin/scope-members/{userId}/{role}` gỡ. Phạm vi họ không quản lý trả 403, có tồn tại hay không. Danh sách người và vai trò của cả workspace (`/admin/users`, `/admin/roles`) vẫn đóng với họ.
  Họ không nhận link mời khi email không gửi được (chỉ admin workspace nhận), không thêm được người có tên miền mà kết nối SSO của phạm vi khác đã xác minh (409 `member_not_addable`), và không tự gỡ vai trò `admin` của mình.
- **`app.Options.ScopeParent`:** sản phẩm nói phạm vi nào nằm trong phạm vi nào, để admin của account quản lý được người của một nhóm bản ghi trong account.

## [1.5.0] - 2026-12-27

Tương thích với 1.4.x. Có một migration nền mới (0111 thêm bảng `meta_sms`): chạy `db-migrate` (hoặc `<service> migrate up`) trước khi khởi động bản mới.

### Thêm

- **`app.Options.ScopedRoles`:** sản phẩm quyết định vai trò theo phạm vi nào có hiệu lực, từ các vai trò đã gán cho người gọi. Ví dụ vai trò trên một nhóm bản ghi thành vai trò trên từng bản ghi đang ở trong nhóm. Hàm chạy ở mỗi request của người có vai trò theo phạm vi, kết quả không được cache; hàm lỗi thì trả 503. Vai trò bị bỏ ra không có tác dụng ở đâu cả, kể cả mức `scopeAdmin` của SSO. `/auth/me` và màn hình quản trị vẫn hiện vai trò đã gán (`RequestContext.GrantedScopedRoles`).
- **`GET /auth/me` trả thêm `scopedRoles`:** các vai trò người gọi chỉ giữ trong một phạm vi, mỗi mục `{role, scopeType, scopeId}`, `[]` khi không có. Giao diện dùng nó để biết ai là admin của một phạm vi; `roles` vẫn chỉ là vai trò toàn workspace.
- **Gửi SMS, `pkg/messaging/sms` (mặc định tắt, migration 0111):** đặt `SMS_URL`, `SMS_PAYLOAD` và `SMS_COUNTRIES` thì sản phẩm gửi bằng `state.SMS.Send(ctx, sms.Message{Tenant, To, Text, Key})`; chương trình không có `state` thì dùng `sms.FromEnv(pool)`. Nhà cung cấp nhận JSON hoặc form (Twilio). `Key` giữ cho một việc chạy lại không gửi lần hai trong 24 giờ.
  Giới hạn chống lạm dụng, đếm chung cho mọi bản chạy của dịch vụ: chỉ gửi tới đầu số trong `SMS_COUNTRIES` (bắt buộc), 5 tin mỗi số mỗi giờ (`SMS_PER_NUMBER`), 100 tin mỗi tenant (`SMS_PER_TENANT`) và 1.000 tin cả dịch vụ (`SMS_PER_DAY`) trong 24 giờ. Vượt thì `sms.ErrLimit`. Số điện thoại nằm trong `meta_sms` tới tin nhắn đầu tiên sau 24 giờ, không có trong log.
  Số đo `metap_sms_total{outcome}`, luật cảnh báo `SmsFails` và `SmsLimit`.

## [1.4.0] - 2026-12-27

Tương thích với 1.3.x, trừ hai mục "Thay đổi hành vi" của SSO và các thay đổi tier 2 của `pkg/auth/sso` bên dưới. Có hai migration nền mới (0109 thêm ba cột vào bảng việc; 0110 thêm bảng kết nối SSO và chép cấu hình SSO cũ sang): chạy `db-migrate` (hoặc `<service> migrate up`) trước khi khởi động bản mới; sản phẩm mỗi tenant một database thì migrate cả database của các tenant (`tenant-manager migrate-tenants`). Trước khi nâng cấp, xem workspace nào đang bắt buộc SSO mà chưa chứng minh domain nào (mục "Thay đổi hành vi").

### Thêm

- **Dòng log tự có id, `pkg/kit/logs`:** dòng nào ghi bằng `slog.*Context(ctx, …)` cũng có `request_id`, `trace_id`, `tenant_id`, `user_id`, và với việc trong hàng đợi là `job`, `kind`, `about` (bản ghi mà việc đó nói tới), lấy từ `ctx`. Nơi biết thêm điều gì thì gọi `logs.With(ctx, …)`. Khoá mà dòng log đã tự ghi thì giữ nguyên, không bị lặp.
  Các dòng log có sẵn của metap đã chuyển sang dạng này; luật `sloglint` trong `.golangci.yml` giữ như vậy.
- **`LOG_FORMAT=json` (mặc định `text` như cũ):** mỗi dòng log là một JSON, cho kho log tìm theo trường.
- **`LOG_REQUESTS` (mặc định `all` như cũ):** dòng "request completed" được ghi cho mọi request, chỉ request có mã từ 500 (`failed`), hoặc không ghi (`none`). Dòng này nay có cả tenant và người gọi, dù chỉ biết được chúng sau khi đăng nhập được kiểm tra.
- **Việc trong hàng đợi giữ id của request đã gọi nó:** migration 0109 thêm `request_id`, `traceparent` và `about` vào `meta_queue_jobs`. Log của việc, và các lần gọi nó gửi đi, mang id của request gốc thay vì id của việc; id của việc nằm ở trường `job`. Việc theo lịch vẫn dùng id của chính nó.
  Nhiều việc chạy chung (`RunMany`) có mỗi việc một dòng "job done".
- **`metap_db_statement_seconds{pool,does}` trên `/metrics`:** thời gian của câu SQL, theo loại câu, tách database của dịch vụ (`service`) với của tenant (`tenant`). API mới: `db.Trace(cfg, pool)`; `db.LogSlow` vẫn dùng được.
- **`metap_call_duration_seconds{to,status}`:** thời gian gọi dịch vụ khác. Bọc client bằng `MetricsRegistry.Calls("tên", nil)`; giao thức khác HTTP thì gọi `Called`.
- **`metap_build_info{version,metap,go}`:** bản nào đang chạy. `version` lấy từ `SERVICE_VERSION`, không có thì là commit lúc build.
- **`pkg/observe`:** cho chương trình nhỏ không chạy trên `app`: `Init` đặt log, `Around` thêm `/metrics`, id, số đo và dòng log cho mỗi request, `Counts` hiện bộ đếm, `Serve` chạy tới khi được bảo dừng (`SHUTDOWN_DELAY_SECONDS`).
- **Luật cảnh báo và dashboard có sẵn, `pkg/observe/rules`:** 10 luật Prometheus (kèm bài thử cho `promtool`) và một dashboard Grafana cho mọi chương trình chạy trên metap: dịch vụ hay thứ nó cần bị mất, request lỗi hoặc chậm, việc trễ hoặc hỏng, outbox tụt lại, pool thiếu. Chương trình là target có nhãn `service`; target khác (node, database) không bị tính nhầm.
  Dùng thẳng file, hoặc chép vào sản phẩm rồi so với `rules.Files` trong một bài thử. Sản phẩm chỉ viết luật cho nghiệp vụ của mình.
- **`httpx.ParseTraceContext`:** nối tiếp một `traceparent` không đến qua HTTP.
- **Trace, `pkg/observe/spans` (mặc định tắt):** đặt `OTEL_EXPORTER_OTLP_ENDPOINT` thì mỗi request, lần gọi dịch vụ khác, câu SQL, lần chờ kết nối, việc trong hàng đợi và lần gửi sự kiện là một span, gửi đi bằng OTLP qua HTTP. Không đặt thì không có gì chạy thêm và `/metrics` giữ nguyên định dạng.
  Id lấy từ `httpx.TraceContext`, nên `trace_id` trong log và trong trace là một. Việc nằm trong trace của request đã gọi nó, kể cả khi nhiều việc chạy chung. Span có câu lệnh SQL nhưng không có tham số, có route nhưng không có đường dẫn thật. `/health`, `/ready` và `/metrics` không có span. Kho trace bị mất thì span mất theo, request không phải chờ.
  Các biến khác của OpenTelemetry vẫn dùng được, như `OTEL_SERVICE_NAME`, `OTEL_TRACES_SAMPLER`. Giao thức riêng (gRPC) thì gọi `spans.Enter` cho phần đến và `spans.Start` cho phần đi. `spans/spanstest` cho bài thử xem span được gửi.
- **`TRACE_SLOW_MS` (mặc định 500):** khi trace đang bật, `http_request_duration_seconds` kèm `trace_id` (exemplar) cho request lỗi hoặc chậm từ mức này. Nên bằng mức mà kho trace giữ lại.
- **`TRACE_PARTS_MS` (mặc định 100):** câu SQL và lần chờ kết nối chỉ được gửi khi request, job hoặc message chứa chúng bị lỗi hoặc lâu từ mức này. Gửi hết thì tốn gấp ba mà gần như không ai đọc. Đặt `0` để gửi tất cả, ví dụ khi dev.
- **`INTERNAL_PORT` (mặc định không có):** `/metrics`, `/health` và `/ready` chuyển sang cổng riêng này, cổng của dịch vụ trả 404 cho chúng, nên dù cấu hình route sai cũng không lộ ra ngoài. Đặt biến này thì probe và Prometheus phải hỏi cổng mới. Chương trình khác dùng `httpx.ServeApart`.
- **`metap_job_age_seconds{kind}`:** từ lúc việc vào hàng đợi đến lúc xong, gồm thời gian chờ và mọi lần thử lại. Dùng để đo lời hứa như "99,9 % đơn xong trong một phút".
- **Lời hứa với người dùng (SLO):** sản phẩm ghi ba số cho mỗi lời hứa (`promise:asked:rate5m`, `promise:broken:rate5m`, `promise:allowed`), `pkg/observe/rules` lo phần còn lại: `PromiseBreaks` khi mức lỗi của 30 ngày sẽ hết trong 2 ngày, `PromiseSlips` khi hết trong 5 ngày, và ô "còn bao nhiêu" trên dashboard. Không ghi thì không có gì chạy.
- **`recordclient` gửi kèm id của request và `traceparent`**, nên log của dịch vụ phía sau có cùng `request_id`.
- **SSO nhiều kết nối, phần nền (roadmap 133 PR 1, migration 0110):** một database giữ được nhiều kết nối SSO (`meta_sso_connections`), mỗi kết nối một nhà cung cấp OIDC hoặc SAML. Mỗi domain thuộc một kết nối (`meta_sso_domains.connection_id`), và địa chỉ email được đưa tới kết nối đã chứng minh domain của nó. Subject của nhà cung cấp gắn với thành viên theo từng kết nối (`meta_user_identities`), nên hai nhà cung cấp trả cùng một `sub` là hai người.
  Route mới: `GET /auth/sso/{connection}/start` (OIDC lẫn SAML), `GET /auth/saml/c/{connection}/metadata`, `POST /auth/saml/c/{connection}/acs`. Mọi kết nối OIDC dùng chung `/auth/sso/callback`. `GET /auth/sso/discover` trả thêm `connectionId` và `connectionName`, và `startUrl` giờ là route theo kết nối.
  Route cũ (`/auth/sso/start?tenant=`, `/auth/saml/{tenant}/*`) và `/admin/sso` vẫn chạy như trước, trên kết nối tenant-wide cũ nhất của mỗi giao thức, tới v2. Migration 0110 biến cấu hình OIDC và SAML đã lưu thành hai kết nối giữ nguyên id. Kết nối SAML từ cấu hình cũ giữ entity ID và ACS theo tenant, nên không phải đăng ký lại ở nhà cung cấp. Thành viên đã đăng nhập bằng SSO vẫn vào đúng tài khoản cũ.
- **API quản lý kết nối SSO (roadmap 133 PR 2):** `GET/POST /admin/sso/connections`, `GET/PUT/DELETE /admin/sso/connections/{id}`, `POST …/{id}/domains`, `DELETE …/{id}/domains/{domain}`, `POST …/{id}/domains/{domain}/verify` và `POST …/{id}/test` (hỏi nhà cung cấp xem cấu hình có dùng được không, không đăng nhập ai). Tối đa 50 kết nối mỗi database (409 `sso_connection_limit`) và 20 domain mỗi kết nối. Domain của kết nối khác thì không thêm được (409 `sso_domain_taken`): gỡ ở kết nối kia trước, và nếu domain đó đã được chứng minh thì chuyển sang không phải chứng minh lại.
  Mỗi kết nối OIDC có client secret riêng. Chỉ chủ workspace bật được `enforced`, admin nào cũng tắt được. Mọi thay đổi vào nhật ký trong cùng transaction, với id của kết nối làm bản ghi.
- **Kết nối SSO theo phạm vi và admin của phạm vi (roadmap 133 PR 3):** `POST /admin/sso/connections` nhận `scopeType` và `scopeId` (cố định sau khi tạo). Người đăng nhập qua kết nối đó nhận `defaultRole` và các role theo `roleMap` **bên trong phạm vi** (`meta_role_assignments` có scope), không có role nào trên cả workspace. Kết nối theo phạm vi không nhận một thành viên có sẵn khi người đó có quyền vượt ra ngoài phạm vi (role cả workspace, role ở phạm vi khác, hoặc là chủ workspace): đăng nhập bị từ chối 403, không gắn ai. Mỗi phạm vi tối đa 3 kết nối.
  Mức truy cập mới `scopeAdmin` (`access.ScopeAdmin`, `access.AdminOfScope`, `kernel.Gate.ScopeAdmin`/`ScopeAdminDurable`): admin của workspace, hoặc người giữ role `admin` trong một phạm vi. Chín thao tác `/admin/sso/connections*` dùng mức này. Admin của phạm vi chỉ thấy và sửa kết nối của phạm vi mình (kết nối khác trả 404), không tạo được kết nối cả workspace, và mọi phần quản trị khác vẫn đóng với họ. Admin của phạm vi không phải admin của workspace.
  Kết nối theo phạm vi nhận một domain đã được gỡ khỏi kết nối khác thì phải chứng minh lại với token mới, không thừa hưởng bằng chứng của người khác.
- **`identity.FindLinkedMember` / `identity.LinkIdentity`:** tìm và gắn thành viên theo subject của một kết nối SSO.

### Thay đổi hành vi

- **Bắt buộc SSO theo domain thay vì cả workspace (roadmap 133, Q1):** kết nối `enforced` chỉ chặn đăng nhập bằng mật khẩu hoặc passkey của người có email thuộc domain **đã chứng minh** của kết nối đó. Người có email domain khác trong cùng workspace vẫn dùng mật khẩu, chủ workspace vẫn dùng được như trước. Workspace có một kết nối `enforced` phủ mọi domain của nhân viên thì không khác trước.
  Kiểm tra trước khi nâng cấp: workspace nào đang `enforced` mà kết nối chưa có domain nào được chứng minh, thì sau khi nâng cấp không ai bị chặn nữa. Chứng minh domain (`POST /admin/sso/connections/{id}/domains/{domain}/verify`) để chặn lại.
- **OIDC và SAML bật cùng lúc được:** `/admin/sso` và `/admin/sso/saml` không còn từ chối bật giao thức này khi giao thức kia đang bật, vì mỗi kết nối chỉ đăng nhập email thuộc domain của nó.

### Thay đổi `pkg/auth/sso` (tier 2)

- Bỏ `SaveOidcConfig`, `StoredOidcConfig`, `OidcConfigFor`, `DeleteOidcConfig`, `SaveSamlConfig`, `StoredSamlConfig`, `SamlConfigFor`, `DeleteSamlConfig`, `ProviderOf`, `TenantsForEmailDomain` và `Domains`. Dùng `SaveConnection`, `ConnectionByID`, `DefaultConnection`, `ConnectionForDomain`, `ListConnections`, `DeleteConnection` và `DomainsOf`.
- `SyncDomains` và `DomainVerifiedFor` nhận id kết nối thay cho tenant, `MarkDomainVerified` không còn nhận tenant, `CreateSSOState` nhận id kết nối, và `SSOState` có thêm `Connection`.
- `SSOEnforced(ctx, db, tenant)` thành `SSOEnforcedFor(ctx, db, address)`. Thêm `CreateConnection`, `CountConnections(ctx, db, scopeType, scopeID)` (tổng số và số trong phạm vi), `MaxConnections`, `MaxConnectionsPerScope`, `AddDomain(ctx, db, connection, domain, keepProof)`, `ReleaseDomain` và `ErrDomainTaken`.
- `meta_tenant_auth_configs` không còn được đọc hay ghi. Bảng vẫn còn đó để quay về được (`0110` down), và sẽ bị xoá ở v2.

### Sửa

- **Lưu cấu hình SAML không còn xoá domain của OIDC (và ngược lại):** trước đây mỗi lần lưu, domain không có trong danh sách vừa lưu đều bị xoá, kể cả domain giao thức kia đã chứng minh. Giờ mỗi kết nối chỉ sửa domain của chính nó. Domain bỏ khỏi danh sách vẫn giữ bằng chứng, nên đặt lại thì không phải chứng minh lại.
- **Máy chạy Postgres chết hẳn thì dịch vụ không còn chờ theo nó:** máy mất điện hay mất mạng không báo gì, nên kết nối cũ tới nó treo nhiều phút, và request nào lấy phải kết nối đó cũng chờ hết giờ dù bản dự phòng đã lên thay. Giờ kết nối tự đóng khi máy bên kia không trả lời 10 giây ở tầng TCP; câu SQL chậm hay server bận không bị tính. Kết nối mới chờ tối đa 10 giây (trước là 2 phút), trừ khi địa chỉ có `connect_timeout`.
  Áp dụng cho pool của `db.Connect` và database của tenant. Tự mở pool thì gọi `db.LeaveDead(&cfg.ConnConfig.Config)`.
- **Dịch vụ không khởi động được khi `PUBLIC_APP_URL` là `http`:** với địa chỉ không phải localhost và không đặt `WEBAUTHN_*`, giờ khoá bảo mật và passkey tự tắt kèm một dòng cảnh báo, vì trình duyệt chỉ cho dùng chúng qua https. Có đặt `WEBAUTHN_RP_ID` hoặc `WEBAUTHN_ORIGINS` mà sai thì vẫn dừng như cũ.

## [1.3.0] - 2026-12-25

Cộng thêm, tương thích với 1.2.x. Có năm migration nền mới (0104, 0106 và 0108 thêm bảng, 0107 thêm một bảng và trigger đếm lần đổi quyền, 0105 thêm một index cho outbox và chặn ghi vào outbox trong lúc tạo, thường dưới một giây): chạy `db-migrate` (hoặc `<service> migrate up`) trước khi khởi động bản mới; sản phẩm mỗi tenant một database
thì migrate cả database của các tenant (`tenant-manager migrate-tenants`). Trước khi nâng cấp, xem lại các biến `RATE_LIMIT_*`, `AUTH_RATE_LIMIT_*` và `AUTH_SESSION_ABSOLUTE_MAX_SECONDS`: trước đây chúng không có tác dụng, nay có.

### Thêm

- **Nhật ký cũ ra kho file, `audit.Archive` / `DropArchived` / `RestoreArchived` / `VerifyArchive` (mặc định không chạy):** `Archive` ghi các dòng trước một mốc thời gian ra kho theo từng đoạn liền nhau của chuỗi hash, đọc lại file đó và tính lại chuỗi rồi mới ghi nhận vào `meta_audit_archives` (migration 0108). Nó không xoá gì.
  `DropArchived` bỏ partition của tháng đã nằm trọn trong kho; việc này cần quyền chủ bảng nên thường do tiến trình khác chạy. `RestoreArchived` đưa một khoảng thời gian trở lại tới một hạn. `VerifyChain` kiểm tra từ chỗ kho kết thúc và báo `archived`; trang cuối của lịch sử có `archivedBefore`.
  Dòng từ trước khi có chuỗi hash không có `seq`, nên tháng của chúng ở lại database.
- **Tenant ngủ, `tenancy.StatusAsleep` và `TenantWaker` (mặc định không có):** registry có thể trả lời rằng database của một tenant đang cất đi. Request đầu tiên cần tới nó sẽ gọi `Wake` và đợi, tối đa 20 giây, rồi chạy tiếp như thường; các request cùng lúc đợi chung một lần gọi. Không dậy được thì trả 503 như khi tenant đang chuyển chỗ.
- **`REQUESTS_AT_ONCE` (mặc định 0 = không giới hạn) và `httpx.AtOnce`:** số request một tiến trình xử lý cùng lúc; request vượt quá nhận ngay 503 `too_busy` kèm `Retry-After`. Khi database bị treo, request đứng chờ dồn lại tới lúc tiến trình hết bộ nhớ và mất tất cả; có giới hạn thì tiến trình sống sót.
  `/health`, `/ready` và `/metrics` không bị tính.
- **`metap_dependency_up{name}` trên `/metrics` và `app.Options.Dependencies`:** cứ mỗi `METRICS_DATABASE_SECONDS`, tiến trình hỏi thật những thứ nó cần (database của nó, và những gì sản phẩm khai báo như broker, kho file): 1 là trả lời, 0 là mất. Thứ bị treo sau 5 giây cũng tính là mất. `/ready` không dùng số này. Dịch vụ không chạy trên `app` dùng thẳng `MetricsRegistry.Watch`. `S3ObjectStore.Ping` hỏi bucket.
- **`LOG_SLOW_QUERIES_MS` (mặc định 0 = tắt):** ghi log câu SQL chạy lâu hơn chừng này, kèm `request_id` của request hay id của việc đã gọi nó. Chỉ ghi câu lệnh, không ghi tham số.
- **`httpx.AttachRequestIDs` và `httpx.WithRequestIDs`:** chuyển `x-request-id` cùng `traceparent` sang dịch vụ phía sau, và đặt id cho việc không bắt đầu từ HTTP.
- **`MetricsRegistry.Middleware` dùng được với `http.ServeMux`:** nhãn `route` lấy từ mẫu đường dẫn của mux.
- **`JOBS_LEASE_SECONDS` (mặc định 60 như cũ):** tiến trình chết đột ngột thì việc nó đang làm nằm chờ chừng này giây rồi tiến trình khác nhận lại. Sản phẩm có việc ngắn mà gấp thì đặt thấp hơn. Tiến trình còn sống gia hạn ba lần trong khoảng đó.
- **`queue.WaitIfAway(err)`:** việc trong hàng đợi gặp database hay kho file của chính mình đang mất kết nối thì đợi rồi chạy lại mà không tính vào số lần thử, tối đa một ngày. Nơi viết handler tự gọi; không gọi thì như cũ. Đừng dùng cho máy chủ của người khác.
- **Tạo nhiều bản ghi một lượt, `action.Creator` và `Service.CreateAll`:** ghi các bản ghi đi cùng nhau, có thể của nhiều entity, trong một lần gửi tới Postgres: được hết hoặc không được gì. Mỗi bản ghi vẫn qua đủ kiểm tra quyền, dữ liệu, sự kiện và lịch sử như `Create`. Nơi gọi tự đặt id bằng
  `action.NewID()` (tăng theo thời gian, nên index ghi nối đuôi) để bản ghi này trỏ tới bản ghi kia, và không nhận lại bản ghi. Đây là interface riêng, không thuộc `Backend`: lớp bọc `Backend` để chặn `Create` sẽ không vô tình cho lọt đường này.
- **Tạo và sửa nhiều bản ghi một lượt, `action.Changer` và `Service.ChangeAll`:** như `CreateAll`, kèm các bản ghi cần sửa. Một bản ghi đã bị người khác sửa (sai `Version`) thì cả lượt bị từ chối với `version_conflict`. Các bản ghi cùng entity đứng liền nhau là một câu SQL, cả với `CreateAll`.
- **Nhiều việc trong hàng đợi chạy chung, `queue.Handler.RunMany` và `Most` (mặc định không có):** khi nhiều việc cùng loại của một tenant đang chờ, handler nhận chúng một lượt và làm hết hoặc không làm gì. Lượt đó lỗi thì từng việc chạy riêng bằng `Run`, nên một việc sai không giữ các việc khác.
  Đo ở podzone, việc tạo đơn: CPU của Postgres mỗi đơn giảm từ 15,9 xuống 7,6 ms. `queue.Move` cũng chuyển cả lô bằng một câu SQL.
- **Index nhiều cột, `EntityDefinition.Indexes` (mặc định không có):** `{Fields: []string{"storeId", "-createdAt"}}` là cột mà danh sách lọc theo, rồi cột nó sắp xếp theo; `id` tự nối vào sau. `{"-createdAt"}` đứng một mình cũng được, cho danh sách không lọc. Trước đây không index nào có cả hai, nên
  Postgres đọc và sắp xếp mọi bản ghi của một shop chỉ để hiện 20 dòng. Index này thay cho index riêng của cột đầu. Entity không khai báo thì không có migration mới. API mới: `metadata.EntityIndex`, `IndexField`.
- **`PERMISSION_CHANGES_AT_ONCE` (mặc định tắt):** role hay policy đổi ở tiến trình nào thì cũng có hiệu lực ngay từ request đăng nhập kế tiếp ở mọi tiến trình, thay vì hết `ROLE_CACHE_TTL_SECONDS` hay
  `POLICY_CACHE_TTL_SECONDS`. Migration 0107 đếm mỗi lần đổi trong `meta_permission_version` bằng trigger, nên sửa bằng SQL tay cũng tính; câu SQL kiểm tra phiên đăng nhập đọc luôn số đó, nên không tốn thêm câu nào. Nhờ vậy bật
  được `POLICY_CACHE_SNAPSHOTS` mà vẫn thu hồi quyền ngay. Cần `IDENTITY_IN_TENANT_DATABASE`, hoặc service một database. Request bằng API key vẫn theo thời hạn cũ. API mới: `identity.CheckLoginAndVersion`.
- **Chia tenant cho từng nhóm tiến trình, `tenancy.PartialRegistry` (mặc định không có):** registry chỉ biết một phần tenant thì tiến trình chỉ phục vụ, quét và hẹn việc cho phần đó. Request cho tenant ở nhóm khác nhận 421 kèm header
  `X-Tenant-Elsewhere` có id của tenant, kể cả khi handler định trả 401 hay 500, để proxy phía trước gửi lại đúng nơi. Việc của tenant đó nằm chờ, không bị tính là lỗi. Sản phẩm có registry đủ tenant thì không đổi gì. API mới:
  `tenancy.StatusElsewhere`, `ErrTenantElsewhere`, `WatchElsewhere`, `Router.Partial`, `errcode.TenantElsewhere`.
- **Lịch chạy cho mọi tenant, `app.Options.Schedules` (mặc định không có):** tới giờ của một biểu thức cron, mỗi tenant đang hoạt động nhận một việc trong hàng đợi. Mọi việc của một lần mang cùng một mốc giờ (`queue.Slot.At`), dù chạy
  sớm hay muộn. Nhiều tiến trình cùng chạy vẫn chỉ tạo một lần; dừng qua vài mốc thì chỉ bù mốc cuối, và tenant còn việc cũ chưa xong không nhận thêm. `Over` rải giờ bắt đầu ra một khoảng để không dồn vào database. Cần migration
  0106. Khác `pkg/jobs/cron`, vốn do người dùng định nghĩa và chỉ đọc một database. API mới: `queue.Schedule`, `Slot`, `RunSchedules`, `CheckSchedules`.
- **Giới hạn theo tenant (mặc định tắt):** `TENANT_REQUESTS_PER_SECOND` (0 = không giới hạn) chặn số request đã đăng nhập của cả một tenant tới một tiến trình, trả 429 `too_many_requests` kèm `Retry-After`. Tenant im một lúc được
  dồn tối đa 5 giây. Chỉ tính theo tenant trong token hay API key, không theo header `X-Tenant-ID`, và request không đăng nhập không bị tính. Mỗi tiến trình đếm riêng, nên trần thật bằng số tiến trình nhân lên. Registry đặt
  được mức riêng cho từng tenant qua `tenancy.TenantRouting.Limits` hoặc interface `tenancy.TenantLimits`; sản phẩm đọc giới hạn của mình bằng `Router.Limit(ctx, tenant, tên, mặc định)`. API mới: `tenancy.LimitRequestsPerSecond`, `middleware.TenantLimiter`.
- **`app.Options.EventsWanted` (mặc định nil = ghi hết):** chọn theo topic sự kiện nào được ghi vào outbox. Sự kiện không ai đọc vẫn tốn một lần ghi, một lần đánh dấu và một lần xóa. Entry lịch sử và việc trong hàng đợi luôn
  được ghi. API mới: `outbox.Only`, `outbox.Wanted`.
- **`tenancy.WithoutSavepoints(ctx)`:** các lần đọc và ghi trong một unit of work chạy thẳng trên transaction của unit, bớt hai câu SQL cho mỗi lần. Đổi lại không hủy riêng được một phần: ai đi tiếp sau một lần ghi bị từ
  chối thì `Commit` trả `tenancy.ErrUnitSpoiled` và không giữ lại gì. Chỉ có tác dụng ở chỗ gọi.
- **`tenancy.Router.View`:** như `Begin` nhưng cho người chỉ đọc. Tenant có database riêng được đọc không cần transaction, bớt `begin` và `commit`. `action.Service` và kho policy dùng nó cho mọi lần đọc; tenant theo schema như cũ.
- **`storage.TenantRemover` (`s3store` có sẵn):** `StoredTenants` liệt kê tenant còn file trong kho, `DeleteTenant` xóa mọi object và upload dở của một tenant. Dùng cho tenant đã bị xóa; metap không tự gọi. Kho thật (SeaweedFS) vẫn
  liệt kê tenant đã hết file, vì nó giữ thư mục rỗng.
- **`GET /admin/owner` có thêm `workspaceName`:** tên mà owner phải gõ để xóa workspace, rỗng khi service không quản lý workspace.
- **`tenancy.Router.IdentityPoolToReopen`:** như `IdentityPool`, nhưng mở được cả database của tenant đang tạm ngưng. Chỉ dành cho việc mở lại tenant.
- **`queue.EventAt`:** hẹn một việc chạy vào lúc sau, ví dụ dọn file mà tới lúc đó vẫn chưa ai dùng. Không hủy được, nên việc phải tự xem mình còn cần không. Tuổi của việc tính từ giờ hẹn. Worker và relay phải là bản mới
  trước khi dùng: relay cũ bỏ qua giờ hẹn và cho chạy ngay. Không cần migration.
- **`TENANT_REGISTRY_STALE_SECONDS` (mặc định 0 = tắt):** khi không đọc được danh sách tenant, dùng tiếp câu trả lời cuối cùng trong ngần ấy giây, thay vì mọi request của mọi tenant nhận 503 sau 30 giây. Áp dụng cho tenant
  đang hoạt động và cho hostname đã biết. Đổi lại, tenant bị tạm ngưng trong lúc đó vẫn mở thêm tối đa bằng thời hạn này. Tiến trình vừa khởi động chưa nhớ gì nên không được lợi. API mới: `tenancy.RegistryCache.KeepWhileAway`.
- **`OUTBOX_IDLE_POLL_SECONDS` (mặc định 0 = như cũ):** mỗi tiến trình hỏi outbox của mọi database đang mở hai lần mỗi `AUDIT_DRAIN_POLL_MS`, dù không ai ghi gì. Khi đặt, nó chỉ hỏi dày trong vài giây sau khi chính nó ghi vào
  database đó, còn lại hỏi thưa ngần ấy giây một lần. Entry hay việc do tiến trình khác bỏ lại vì vậy có thể trễ bằng thời hạn này. Migration 0105 thêm index theo topic: trước đây mỗi lần hỏi đọc qua mọi sự kiện chưa phát.
- **`app.Options.Events` (mặc định nil = tắt):** service có database riêng cho mỗi tenant gửi được sự kiện của mọi tenant tới một broker. Trước đây `cmd/outbox-publisher` chỉ đọc một database và chỉ biết RabbitMQ. Sản phẩm viết
  `outbox.Sender` (một hàm `Send`) cho broker của mình, nên metap không kéo thêm thư viện nào. Mỗi database chỉ có một tiến trình gửi tại một thời điểm, theo thứ tự ghi. Broker lỗi thì sự kiện ở lại outbox và được gửi lại, nên
  người nhận có thể thấy một sự kiện hai lần, với cùng `Message.ID`. Có `Events` thì `OUTBOX_EVENTS_UNUSED` không xóa sự kiện chưa gửi. API mới: `outbox.Sender`, `Message`, `Send`, `RunSend`, `HasUnsent`; `EVENTS_BATCH_SIZE`
  (mặc định 500).
- **`GET /ready` và `SHUTDOWN_DELAY_SECONDS` (mặc định 0):** `/ready` trả 503 khi tiến trình đang tắt, `/health` thì không. Trong ngần ấy giây sau SIGTERM service vẫn trả lời, để load balancer kịp chuyển request đi. `/ready`
  không hỏi database.
- **`s3store` không cần khóa cố định:** để trống cả `AccessKey` và `SecretKey` thì SDK tự tìm, ví dụ danh tính của pod. Trước đây để trống thì mọi request lỗi.
- **`GET /metrics` có pool kết nối, hàng đợi việc và outbox,** đều bắt đầu bằng `metap_`. Pool: số pool đang mở, kết nối đang dùng và rảnh, số lần và thời gian phải chờ một kết nối, riêng cho database của service (`pool="service"`) và
  gộp mọi database của tenant (`pool="tenant"`); không tốn truy vấn nào nên luôn có. Mỗi lần chạy một việc được đếm theo kết quả (`metap_jobs_total`) và thời gian. Số việc và số dòng outbox đang chờ, cùng tuổi của cái cũ nhất, cần
  truy vấn nên chỉ có khi đặt **`METRICS_DATABASE_SECONDS` (mặc định 0 = tắt):** đọc trong nền mỗi ngần ấy giây, không đọc khi có người gọi `/metrics`. Nhiều tiến trình thấy cùng một hàng đợi, nên lấy giá trị lớn nhất, đừng cộng. Không
  nhãn nào nêu tenant. `/metrics` vẫn công khai như trước: hãy chặn nó ở ingress. API mới: `queue.Worker.Ended`.
- **`POLICY_CACHE_SNAPSHOTS` (mặc định tắt):** giữ cả policy cấp bản ghi và cấp trường trong bộ nhớ, cùng thời hạn `POLICY_CACHE_TTL_SECONDS`. Khi tắt, mỗi lần đọc hay ghi bản ghi hỏi database một lần cho mỗi
  entity; một action ghi nhiều entity hỏi nhiều lần. Đổi lại, policy cấp bản ghi hay trường do tiến trình **khác** sửa có hiệu lực trễ tối đa bằng thời hạn đó, thay vì ngay lập tức; sửa trong cùng tiến trình vẫn
  có hiệu lực ngay. API mới: `permission.MatrixStore.CacheSnapshots`.
- **`JOBS_KINDS` (mặc định trống = mọi loại):** một tiến trình chỉ làm vài loại việc (`a,b`), hoặc làm tất cả trừ vài loại (`-a,-b`), để việc gấp không phải chờ sau việc nặng. Loại mà service không có thì tiến trình không khởi
  động. Loại mà không tiến trình nào làm sẽ nằm chờ, xem `metap_jobs_open`.
- **`app.Options.KeepJobsOfClosedTenants` (mặc định tắt):** việc của tenant bị tạm ngưng hay hết hạn nằm chờ đến khi tenant mở lại, bao lâu cũng được, và không mất lượt thử. Khi tắt, việc vẫn chạy, dùng hết lượt thử trong khoảng một
  phút rồi hỏng. Khi bật, việc của tenant đã xóa kết thúc là `failed` mà không gọi `Handler.Failed`, và mọi việc nằm chờ khi không đọc được danh sách tenant (tối đa một ngày). Việc càng cũ càng được hỏi thưa, tối đa 15 phút một lần,
  nên có thể chạy trễ chừng đó sau khi mở lại. Việc đang chờ vẫn được tính trong `metap_jobs_open`. API mới: `queue.ErrTenantClosed`, `queue.ErrTenantGone`.
- **`s3store` đọc, ghi file lớn theo luồng và nhận upload từng phần:** `storage.Streamer` (`Open`, `PutStream`) không giữ cả file trong bộ nhớ, nên không vướng `MaxGetBytes`. `storage.PartsLinker` (`StartParts`, `PartURL`,
  `FinishParts`, `AbortParts`) cấp link cho trình duyệt gửi từng phần của một file, phần nào lỗi thì gửi lại phần đó. Trình duyệt không phải đọc `ETag`, nên bucket không cần thêm quy tắc CORS. Hai interface riêng: `ObjectStore`
  không đổi. Upload bỏ dở vẫn chiếm chỗ: gọi `AbortParts`, hoặc đặt lifecycle rule cho bucket.
- **`GET /preferences` có `chosen`:** `false` khi người dùng chưa từng chọn ngôn ngữ và `locale` chỉ là mặc định, để giao diện theo ngôn ngữ của trình duyệt. API mới: `identity.ChosenLocale`.
- **JQL có trường `id`:** `id IN ("…", "…")` đọc nhiều bản ghi đã biết id bằng một request, ví dụ các nhóm mà `aggregate` trả về.
- **`IDENTITY_IN_TENANT_DATABASE` (mặc định tắt):** khi bật, tài khoản, phiên, API key, thành viên và audit trail của một tenant nằm trong database riêng của tenant đó
  thay vì database của service. Cần cho service lấy tenant từ `tenant-manager`: nó tạo tài khoản đầu tiên trong database của workspace, nên trước đây không ai đăng nhập
  được. Đăng nhập phải nêu tenant (`tenantId` hoặc header `X-Tenant-ID`); tenant bị tạm ngưng, đã xóa hay không mở được database là lỗi, không bao giờ rơi về database
  chung. API mới: `tenancy.Router.KeepIdentityWithTenant`, `IdentityPool`, `IdentityDB`, `audit.NewTenantPostgresStore`, `tenantctx.WithID`.
  Chưa có: bảo trì partition của bảng audit trong database của tenant (entry vào partition mặc định). `cmd/outbox-publisher` trỏ vào outbox của một tenant thì đặt
  `AUDIT_DRAIN_DISABLED=true`, vì nó ghi chuỗi audit vào database chung.

- **`RefField(...).SameScope("store")`:** tham chiếu chỉ được trỏ tới bản ghi cùng scope (dòng đơn hàng của store này không nêu được sản phẩm của store kia). Database chặn
  bằng khóa ngoại ghép `(storeId, productId)`. Hai entity khai báo cùng scope trên cùng tên trường, bên được trỏ tới dùng `metadata.ScopeKey`, trường scope của bên trỏ là bắt buộc;
  sai thì service không khởi động. Bật nó cho entity đã có cần `migrate generate`; dữ liệu đang trỏ chéo scope làm migration dừng lại.
- **Hàng đợi việc nền, `pkg/jobs/queue`:** cho việc quá lâu với một request, như render ảnh. Action xin việc bằng `Unit.Emit(queue.Event(...))` trong chính `Step` ghi bản ghi, nên thay đổi bị rollback
  thì không có việc nào. Việc đi qua outbox của tenant tới một bảng trong database của service (`meta_queue_jobs`), nên worker chỉ hỏi một database. Service khai báo cách làm từng loại việc bằng
  `app.Options.Jobs`; `JOBS_SLOTS` là số việc chạy cùng lúc trong tiến trình (mặc định 1, 0 = không chạy ở đây). Có thử lại, giới hạn thời gian, nhận lại việc của worker đã chết, báo cho sản phẩm khi việc hỏng hẳn
  (`Handler.Failed`), và các tenant thay phiên nhau. Không cần RabbitMQ. Một việc có thể chạy hơn một lần, nên handler phải cho cùng kết quả khi chạy lại.
- **Bản ghi trả về có `createdBy` và `updatedBy`:** id tài khoản đã tạo và sửa bản ghi lần cuối, trên mọi route đọc và ghi bản ghi. Không có khi bản ghi do việc nền tạo, hoặc với entity ảo. Trước đây muốn hiện
  người viết một ghi chú thì phải đọc audit trail của từng bản ghi. API mới: `action.Record.CreatedBy`, `UpdatedBy`.
- **Link ký sẵn cho file, `storage.Linker`:** trình duyệt tải lên và tải xuống thẳng với kho S3, byte không đi qua service. Link upload chỉ nhận đúng một PUT với đúng số byte và `Content-Type`;
  link luôn nằm trong phần của tenant và hết hạn theo thời gian nơi gọi đặt. `s3store` có thêm `PublicEndpointURL` (địa chỉ kho mà trình duyệt thấy) và `EnsureBucket`. `storage.ObjectStore` không đổi.
- **`app.Options.TenantSecrets`** (và `BootstrapOptions`): service tự đặt nơi tra chuỗi kết nối của tenant, ví dụ `dsn.NewStore` của `tenant-manager`.
- **Tenant theo hostname:** request không có `X-Tenant-ID` hợp lệ thuộc về workspace mà `Host` nêu (`Options.Lifecycle.TenantForHostname`, nhớ 30 giây), không có mới dùng tenant mặc định.
  Tra cứu lỗi thì request không có tenant, không rơi về mặc định. Service không đặt `Lifecycle` thì như trước.
- **Workspace có địa chỉ riêng:** request tới địa chỉ mà `Lifecycle` nhận ra thì link đặt lại mật khẩu và link mời trong mail trỏ về đúng địa chỉ đó (scheme và cổng theo
  `PUBLIC_APP_URL`), và khóa bảo mật, passkey dùng được ở đó mà không cần thêm vào `WEBAUTHN_ORIGINS`. RP ID là hostname của workspace; nếu đặt `WEBAUTHN_RP_ID` là domain cha
  thì các workspace dưới nó dùng chung RP ID đó. Request nêu tenant bằng `X-Tenant-ID` thì như trước. Link hủy xóa workspace vẫn dùng `PUBLIC_APP_URL`, vì địa chỉ của workspace
  đang chờ xóa không còn hoạt động. API mới: `tenantctx.WithOrigin`, `tenantctx.Origin`, `mail.LinkAt`, `webauthn.At`, `webauthn.Config.Shared`.

### Sửa đổi

- **Tìm kiếm chậm trên bảng lớn:** danh sách và thống kê có tìm theo chữ (`search`, lọc trường tìm được, `~` của JQL) giờ được Postgres lập kế hoạch lại cho từng chữ. Trước đây câu lệnh chuẩn bị sẵn dùng một kế hoạch chung, nên tìm một chữ hiếm đọc cả bảng dù đã có index: 1 giây với một triệu dòng, nay vài mili giây.
- **`metap_jobs_total` hiện 0 ngay từ đầu** cho mỗi loại việc tiến trình nhận làm, nên lỗi đầu tiên cũng là một lần tăng đối với cảnh báo.
- **Dòng log `internal error` có `request_id`**, trùng với `requestId` mà client nhận được. Trước đây không biết lỗi thuộc request nào.
- **Việc của tenant có database vừa mất kết nối chạy lại sớm hơn:** hàng đợi hỏi lại sau 1 giây rồi giãn dần tới 15 giây, thay vì luôn 15 giây. Database mất vài giây thì việc trễ vài giây, không còn tới nửa phút.
- **`OUTBOX_IDLE_POLL_SECONDS` không còn bỏ quên việc sau khi mất kết nối:** outbox nào đọc bị lỗi thì được xem lại sau 1 giây rồi giãn dần tới 5 giây, kể cả khi lần ghi cuối đã lâu. Trước đây việc ghi ngay trước lúc mất kết nối nằm chờ hết khoảng nhàn rỗi.
- **Lịch sử được ghi theo lô:** cả lô entry vào chuỗi băm bằng một câu SQL thay vì một câu cho mỗi entry, và hàng chờ trong outbox bị xóa ngay trong transaction đó thay vì đánh dấu rồi dọn sau. Hai tiến trình lấy trùng hàng không còn làm việc thừa. Chuỗi băm và cách kiểm tra không đổi. Tenant có lịch sử nằm
  ở database khác với outbox vẫn đi đường cũ. Id của hàng outbox (cũng là id của entry) giờ tăng theo thời gian. API mới: `PostgresStore.Move`, `outbox.NoteWritten`.
- **Hai tiến trình cùng đánh dấu một loạt dòng outbox không còn khóa chéo nhau** (`deadlock detected` trong log của Postgres; không mất gì vì bên bị hủy làm lại). Việc chuyển sang hàng đợi cũng được đánh dấu cả loạt thay vì
  từng dòng. API mới: `outbox.MarkDone`.
- **Chuyển entry lịch sử từ outbox sang chuỗi hash tốn ít hơn:** không còn tìm trước xem entry đã có chưa. Câu đó phải lập kế hoạch trên phân vùng của mọi tháng, mỗi lần một lượt. Entry gửi hai lần vẫn chỉ được ghi một lần.
  Khi hai tiến trình cùng chuyển cho một database, tiến trình đến sau bỏ qua lượt đó thay vì chờ rồi làm lại đúng những entry ấy.
- **Link hủy việc xóa workspace dùng được với tenant có database riêng** (`IDENTITY_IN_TENANT_DATABASE`). Trước đây workspace bị tạm ngưng ngay khi xin xóa, nên link trong email trả lỗi 500 sau khoảng 30 giây và không ai cứu được
  workspace. Giờ link có id của tenant, được hash cùng với phần bí mật nên không sửa được sang tenant khác, và mở trên host nào cũng được. Link cũ vẫn dùng được như trước. Khi dịch vụ quản lý tenant không trả lời, link không bị
  tính là đã dùng. Email báo xóa cũng được gửi cả khi database của tenant đã bị chặn vào lúc đó.
- **Nhận một việc từ hàng đợi tốn theo số tenant đang chờ, không theo số việc.** Trước đây mỗi lần nhận đọc mọi việc đang chờ; ngay sau một đợt cao điểm, khi thống kê của Postgres còn cũ, 2.000 việc chờ làm mỗi lần nhận mất
  0,3 giây. Các tenant vẫn thay phiên nhau. Trong một tenant, thứ tự giờ theo lúc việc được phép chạy: việc thử lại xếp sau các việc đã chờ sẵn. Không có migration.
- **Vai trò `admin` không còn tốn truy vấn policy khi đọc và ghi bản ghi.** Không policy nào ràng buộc vai trò này, nên câu trả lời giống như trước; trước đây mỗi thao tác vẫn đọc `meta_policies` trong một transaction
  riêng. Có lợi nhất cho việc nền và action chạy với quyền hệ thống. API mới: `permission.SnapshotFor`; dùng nó thay `LoadSnapshot` khi biết ai đang gọi.
- **Một server Postgres không trả lời không còn giữ chân các server khác:** drain audit, việc và sự kiện trước đây hỏi các database lần lượt, nên khi tenant nằm trên nhiều server và một server treo, tenant ở mọi server khác cũng
  chờ theo. Giờ mỗi server một lượt riêng, chạy cạnh nhau; trên một server vẫn lần lượt như trước. Vì vậy `audit.Recorder` và `outbox.Sender` có thể được gọi đồng thời, nhưng chỉ khi database nằm trên nhiều server. Vòng quét tenant
  rảnh và số liệu outbox chờ một server im lặng một lần, không phải mỗi tenant một lần. API mới: `outbox.Rounds`, `outbox.Server`, `tenancy.Router.DedicatedConfig`.
- **Việc của tenant có database riêng chờ khi database đó không trả lời, hoặc khi tenant đang được chuyển chỗ (`migrating`):** trước đây việc hết ba lần thử trong chưa đầy nửa phút rồi bị coi là hỏng, và một database treo giữ một
  slot tới 5 phút. Giờ worker hỏi trước, tối đa 5 giây; không được thì việc quay lại hàng đợi, 15 giây sau hỏi lại, và không tính là một lần thử. Quá một ngày thì việc chạy như trước. API mới: `queue.Worker.Ready`,
  `tenancy.Router.Reachable`.
- **Audit entry được chuyển từ outbox vào chuỗi băm theo lô,** tối đa `AUDIT_DRAIN_BATCH_SIZE` entry mỗi transaction, thay vì hai transaction và chín câu SQL cho mỗi entry. Trên cùng một máy và một database, từ 740-980 lên 7.200 entry mỗi giây. Nội dung chuỗi, thứ tự và cách thử lại không đổi: một entry lỗi vẫn chỉ giữ lại chính nó. API mới: `audit.PostgresStore.RecordAllOnce`, `audit.Pending`.
- **Kiểm tra phiên đăng nhập bằng một câu SQL thay vì ba:** thành viên còn hoạt động, phiên chưa bị kết thúc và lúc dùng gần nhất. Mã lỗi và thông báo như cũ. API mới: `identity.CheckLogin`, `identity.ErrSessionEnded` (cũng là `ErrSessionRevoked`).
- **Outbox được dọn:** dòng đã xử lý xong bị xóa sau `OUTBOX_KEEP_DAYS` ngày (mặc định 7, 0 = giữ mãi). Trước đây `meta_outbox_events` chỉ lớn lên, và mỗi sự kiện chép cả bản ghi, nên dữ liệu đã sửa
  hay đã xóa vẫn còn ở đó. Dòng bị bỏ vì lỗi (`last_error`) được giữ, vì có thể là bản duy nhất của một entry audit. Triển khai không chạy `outbox-publisher` thì đặt `OUTBOX_EVENTS_UNUSED=true`: sự kiện
  không ai phát cũng bị xóa sau ngần ấy ngày; entry audit và việc đang chờ thì không bao giờ. Đừng đặt nó nếu có `outbox-publisher`. API mới: `outbox.RemoveOld`.
- **`RATE_LIMIT_PER_MS`, `RATE_LIMIT_BURST`, `AUTH_RATE_LIMIT_PER_MS`, `AUTH_RATE_LIMIT_BURST` và `AUTH_SESSION_ABSOLUTE_MAX_SECONDS` không có tác dụng với service chạy bằng `app.Run`:** không ai đọc chúng, nên
  service luôn dùng mặc định. Nay chúng được đọc lúc khởi động, và giá trị sai làm service dừng lại. Hãy xem lại các biến này trước khi nâng cấp, vì giá trị đang đặt sẽ bắt đầu có hiệu lực.
- **Giới hạn số request khóa người gọi lâu hơn mức đã đặt:** nhiều request bị từ chối cùng lúc vẫn trừ token, nên sau khi dừng lại người gọi vẫn nhận 429. Nay request bị từ chối không tốn gì,
  và `Retry-After` là lúc có token kế tiếp.
- **Database không trả lời lúc kiểm tra người gọi là 503 `auth_context_unavailable`,** trước đây là 401. Trình duyệt hiểu 401 là hết phiên, nên một lần database khởi động lại là mọi người bị đăng xuất.
  Lỗi thật được ghi vào log. Tenant đang migrate hoặc đang tạo là 503 `tenant_unavailable`; tenant bị tạm ngưng hay đã xóa vẫn là 401.
- **Pool của database riêng từng tenant được đóng khi không dùng 10 phút.** Trước đây pool hết hạn chỉ bị bỏ khỏi bộ nhớ đệm mà không đóng, nên kết nối và goroutine của nó còn lại, và pool đang
  dùng cũng bị thay sau 10 phút. Pool có kết nối đang dùng không bị đóng.
- **Vòng chuyển audit chỉ mở database của tenant đang dùng.** Trước đây nó mở database của mọi tenant và hỏi mỗi 500 ms, nên mỗi tenant luôn giữ ít nhất một kết nối. Database của tenant không ai dùng
  được ghé qua một lần lúc khởi động và mỗi `AUDIT_DRAIN_SWEEP_SECONDS` (mặc định 300, 0 = tắt), bằng một kết nối rồi đóng ngay. Entry do tiến trình khác ghi vào một tenant như vậy có thể tới chuỗi
  audit chậm hơn, tối đa bằng khoảng đó. API mới: `tenancy.Router.OpenDedicatedPools`, `HasOpenPool`, `ConnectDedicated`, `audit.HasPending`.
- **Thống kê không có dòng nào trả về danh sách rỗng,** trước đây `data` là `null` và trang dùng `useAggregate` coi như chưa có câu trả lời.
- **Tham chiếu tới bản ghi không tồn tại** là lỗi 400 `validation_failed` trên đúng trường đó, trước đây là 500. Đổi một bản ghi đang được trỏ tới theo cách làm hỏng tham chiếu là 409 `record_referenced`.
- **`RABBITMQ_URL` không còn bắt buộc với service.** `outbox-publisher` và `cron-scheduler` vẫn cần.
- **Tenant trong context của request đã đăng nhập là tenant của token,** kể cả khi header `X-Tenant-ID` nêu tenant khác.

## [1.2.0] - 2026-12-15

Cộng thêm, tương thích với 1.1.x; không có migration mới.

### Thêm

- **`mail.Mailer.Send(ctx, to, subject, body)`:** gửi một email văn bản tới một địa chỉ, cho thông báo riêng của sản phẩm (ví dụ cảnh báo). `to` phải là
  một địa chỉ trần: kèm tên, nhiều địa chỉ hay ký tự xuống dòng (chèn header) bị từ chối với `mail.ErrBadRecipient`. Các email tài khoản đi qua cùng hàm nên
  cũng được kiểm như vậy.

## [1.1.0] - 2026-12-15

Thêm WebAuthn (khoá bảo mật và passkey) làm yếu tố thứ hai, xác nhận lại bằng khoá, đăng nhập không mật khẩu bằng passkey, và SCIM Groups. API cộng thêm, tương thích với 1.0.x. **Trước khi khởi động bản mới:**
DB đã chạy v1.0.0 chạy **một lần** `db-migrate adopt` sau khi backup (nó thêm phần 0071-0073 và chuyển sổ sang 0100-0103, xem "Thay đổi lược đồ"); DB mới chạy `db-migrate` như thường. Cấu hình mới (tùy chọn): `WEBAUTHN_RP_ID`, `WEBAUTHN_ORIGINS`, `WEBAUTHN_RP_NAME`; không đặt RP ID và không có
`PublicAppURL` thì tính năng tắt. Đổi RP ID sau khi đã có khoá làm mọi khoá vô dụng.

### Thêm

- **Chính sách khoá theo tenant:** kiểm khi đăng ký khoá (khoá đã có không bị gỡ). `auth.webauthnAllowSyncedKeys` (mặc định `true`; `false` chỉ nhận khoá gắn một
  thiết bị, từ chối khoá đồng bộ đám mây) và `auth.webauthnAllowedAaguids` (danh sách UUID mẫu authenticator, rỗng = nhận mọi mẫu). Từ chối trả 403 `webauthn_key_not_allowed`.
  Thêm `config.EffectiveConfig.GetStrings`.
- **Bộ đếm chữ ký được kiểm trong câu `UPDATE`:** hai lần đăng nhập song song cùng một bộ đếm không thể cùng qua (`identity.ErrStaleSignCount`; khoá không giữ bộ đếm, luôn
  báo 0, vẫn được nhận). Bộ đếm đi lùi hay đứng yên được trả như mọi assertion sai (`webauthn_invalid`) và **ghi log cảnh báo** kèm id tài khoản ở cả ba đường (passkey,
  bước hai, xác nhận lại), để người vận hành thấy khoá có thể đã bị sao chép.
- **`GET /me/mfa` thêm `totp`:** có ứng dụng xác thực hay không, tách khỏi `enabled` (đúng cả khi người dùng chỉ có khoá bảo mật), để giao diện biết có nên đề nghị bật ứng dụng. Thêm trường là thay đổi tương thích.
- **Phương thức đăng nhập ở phiên và audit (roadmap 131, D10):** mỗi phiên ghi cách nó được mở: `password`, `password_code` (mật khẩu rồi mã ứng dụng hoặc mã khôi phục),
  `password_key` (mật khẩu rồi khoá bảo mật), `passkey`, `sso`, `invitation`. `GET /me/sessions` thêm trường `signInMethod` (rỗng với phiên cũ), và mỗi lần đăng nhập ghi một
  audit entry `meta_sessions` (tạo, trong **cùng giao dịch** với hàng phiên, cha là thành viên nên lịch sử của họ có nó) mang `signInMethod` và `ip`, không bao giờ có mật khẩu, mã hay khoá.
  Thêm trường và entry là thay đổi tương thích; mỗi đăng nhập thêm một hàng vào chuỗi audit.
- **Đăng nhập không mật khẩu bằng passkey (roadmap 131, PR 3):** `POST /auth/login/passkey/options` (không cần body, email hay phiên) trả `{ceremonyId, options}` cho
  `navigator.credentials.get`; `POST /auth/login/passkey {ceremonyId, credential, tenantId?}` trả phiên như `/auth/login`. Chỉ khoá đăng ký là passkey (cột `passwordless`) và đã xác minh
  người dùng được nhận; mọi từ chối là một mã `webauthn_invalid`. Một passkey là cả hai yếu tố nên tenant bắt buộc MFA không hỏi bước hai; tenant SSO enforced chặn như mật khẩu
  (owner là ngoại lệ). Khoá tenant mới `auth.passkeyLoginEnabled` (mặc định `true`); mã lỗi mới `passkey_disabled` (403). Có tối đa 10 000 lượt bắt đầu đang chờ; vượt trần thì lượt cũ nhất bị bỏ thay vì từ chối lượt mới, nên một đợt gọi dồn chỉ làm chậm người dùng chứ không khoá passkey của mọi người.
  Thêm endpoint, khoá và mã lỗi là thay đổi tương thích.
- **Đăng ký passkey (roadmap 131, PR 2):** `POST /me/mfa/webauthn/registration` nhận body tùy chọn `{"passkey": true}` (không body vẫn như cũ): khoá phải discoverable và
  authenticator phải xác minh người dùng, nếu không đăng ký bị từ chối (`webauthn_invalid`). Khoá xong có `passkey: true` ở `GET /me/mfa` và ở câu trả lời của `/registration/confirm`
  (cột `passwordless`); khoá đăng ký theo cách thường luôn là `false`. Thêm trường và body tùy chọn là thay đổi tương thích.

- **Xác nhận lại bằng khoá bảo mật cho thao tác nhạy cảm (roadmap 130, D10 pha 2):** `POST /me/mfa/webauthn/assertion/options` rồi `POST
  /me/mfa/webauthn/assertion {credential}` trả `{token, expiresInSeconds}`; token dùng một lần, 2 phút, bắt đầu bằng `wap_`, và được nhận ở mọi chỗ đang
  đòi mã (`code`/`mfaCode`: tắt hai bước, tạo lại mã khôi phục, thêm hoặc gỡ khoá, xoá workspace) thông qua `identity.VerifyMFA`, nên người chỉ có
  khoá không phải dùng mã khôi phục. Chỉ tài khoản có khoá mới dùng được token; chỉ băm được lưu. Tôn trọng `auth.webauthnEnabled`. Thêm endpoint
  và trường là thay đổi tương thích.
- **Tenant bắt buộc MFA: thiết lập bằng khoá bảo mật (roadmap 130, PR 5):** người chưa có yếu tố thứ hai (`mfaSetupRequired`) có thể đăng ký khoá
  thay vì TOTP: `POST /auth/mfa/webauthn/setup/options` `{mfaToken}` trả `options` cho `navigator.credentials.create`, `POST
  /auth/mfa/webauthn/setup/confirm` `{mfaToken, credential}` lưu khoá, hoàn tất đăng nhập và trả mã khôi phục một lần (như đường TOTP). Chỉ nhận
  challenge loại setup; sai origin hay chữ ký tính vào số lần thử của challenge. Tôn trọng `auth.webauthnEnabled`. Xác nhận lại (xoá workspace,
  tắt MFA...) của người chỉ có khoá: ô `mfaCode` nhận mã khôi phục (`VerifyMFA` đã nhận từ PR 1).
- **Đăng nhập bằng khoá bảo mật hoặc passkey (roadmap 130, PR 4):** bước hai của đăng nhập nhận thêm khoá. `POST /auth/login/webauthn/options`
  `{mfaToken}` trả `options` cho `navigator.credentials.get`; `POST /auth/login/webauthn` `{mfaToken, credential}` hoàn tất đăng nhập
  (cùng phiên, cookie và giới hạn như mọi đường khác). Sai chữ ký, sai origin hoặc bộ đếm đi lùi là `webauthn_invalid` và tính vào số lần
  thử của challenge (5 lần thì hết hiệu lực); mỗi lượt `options` dùng được một lần, 5 phút. Phản hồi `/auth/login` khi cần bước hai có thêm
  `mfaMethods` (`totp`, `webauthn`, `recovery`; thêm trường là thay đổi tương thích). `/auth/login/mfa` giữ nguyên. Khoá tenant mới
  `auth.webauthnEnabled` (mặc định `true`): tắt thì không đăng ký khoá mới và bước hai không đưa ra `webauthn`; khoá cũ giữ, mã khôi phục vẫn dùng được.
- **Quản lý khoá bảo mật và passkey của chính mình (roadmap 130, PR 3):** `POST /me/mfa/webauthn/registration` (bắt đầu, trả
  `options` cho `navigator.credentials.create`), `POST /me/mfa/webauthn/registration/confirm` (`name`, `password`, `code` nếu đã có yếu tố thứ hai,
  `credential`; khoá đầu tiên trả mã khôi phục một lần), `PATCH` và `DELETE /me/mfa/webauthn/{id}`; `GET /me/mfa` có thêm `webauthn`
  (danh sách khoá, không có khoá công khai). Tối đa 10 khoá mỗi tài khoản; sai mật khẩu hay mã được đếm vào cùng bộ khoá. Mã lỗi mới
  `webauthn_invalid`, `webauthn_limit`, `webauthn_disabled` (501 khi không cấu hình RP ID). Mọi thay đổi có audit, không ghi nội dung khoá.
  Thêm trường vào `MfaStatus` là thay đổi tương thích. Chưa đăng nhập được bằng khoá (PR 4).
- **`pkg/auth/webauthn`** (tầng 2, thử nghiệm; chuẩn bị WebAuthn, roadmap 130): giao diện `Ceremony` (bắt đầu và hoàn tất đăng ký, đăng nhập bằng khoá
  bảo mật hoặc passkey) trên `go-webauthn/webauthn v0.18.2`, cấu hình RP ID và origin từ `WEBAUTHN_RP_ID`, `WEBAUTHN_ORIGINS`, `WEBAUTHN_RP_NAME`
  (mặc định lấy từ URL công khai của ứng dụng), và `webauthntest.Authenticator` (khoá phần mềm để test, không cần trình duyệt). Mọi từ chối
  xác minh là một lỗi `ErrVerification`; bộ đếm chữ ký đi lùi là `ErrCloned`. Chưa nối vào endpoint nào. Thêm phụ thuộc `go-webauthn/webauthn`
  và `fxamacker/cbor` vào `go.mod`.

- **SCIM Groups** (`/scim/v2/Groups`): nhóm là vai trò tenant-wide của workspace. `GET` (danh sách, `filter=displayName eq "..."`, một
  nhóm), `POST` (tạo vai trò rỗng, không có quyền nào), `PUT` và `PATCH` (thêm, bớt, thay thành viên bằng `add`/`remove`/`replace`,
  kể cả đường dẫn `members[value eq "id"]`), `DELETE` (vai trò không ai giữ). Thành viên đổi qua dịch vụ người dùng của admin nên
  khoá admin cuối cùng, bảo vệ chủ workspace và audit giữ nguyên. `displayName` của nhóm (tên vai trò) không đổi được, và phải
  là tên vai trò hợp lệ (chữ thường, số, gạch dưới). Vai trò gắn với một scope không phải nhóm. `ResourceTypes` và `Schemas` giờ có
  thêm `Group`. Đây là thay đổi tương thích (thêm endpoint).

### Thay đổi lược đồ

- **Gộp migration nền 0000-0073 thành 0100-0103 (ADR-131):** bốn file theo chủ đề (tài khoản và quyền, xác thực, audit và công việc nền, metadata và nội dung), mỗi file có `.down.sql`,
  tạo đúng schema mà 0000-0073 từng tạo (đối chiếu bằng `pg_dump` trên DB dựng bằng hai bộ: schema, dữ liệu role dựng sẵn và số hàng giống hệt). `db-migrate` và `<service> migrate up`
  **từ chối** DB còn sổ cũ với `ErrLegacyHistory`; chạy **một lần** `db-migrate adopt` (hoặc `<service> migrate adopt`) sau khi backup: nó kiểm sổ đúng là 0000-0070 (v1.0.0) hoặc 0000-0073
  với đúng checksum đã phát hành, chạy phần 0071-0073 nếu từ v1.0.0, rồi thay sổ bằng 0100-0103 mà không chạy lại schema. DB mới không cần gì. DB cũ hơn v1.0.0 nâng lên v1.0.0 trước.
  Mọi platform migration giờ đều có down (`PlatformBaseline` = 0). Đây là ngoại lệ có chủ ý của cam kết "migration đã phát hành không sửa" (xem ADR-131), vì chỉ có v1.0.0 phát hành và có đường nâng cấp.
- **Migration 0073 (nay nằm trong 0100-0103):** cột `meta_sessions.sign_in_method` (NULL cho phiên cũ). Có `.down.sql`.
- **Migration 0072 (chuẩn bị passkey, roadmap 131):** cột `meta_webauthn_credentials.passwordless` (mặc định `false`; khoá cũ không đổi) và `meta_webauthn_ceremonies.user_id`
  cho phép `NULL` (lượt đăng nhập chưa biết người dùng). Có `.down.sql`. Thêm vào `identity` (`PasskeyOwner`, `SaveAnonymousCeremony`,
  `TakeAnonymousCeremony`) và vào `pkg/auth/webauthn` tầng 2 (`BeginPasskeyRegistration`, `BeginPasskeyLogin`, `FinishPasskeyLogin`, `Credential.UserVerified`).
- **Migration 0071 (chuẩn bị WebAuthn, roadmap 130):** bảng `meta_mfa_guard` (đếm mã sai và khoá, chuyển từ hai cột của `meta_mfa_factors`;
  giá trị cũ được chép), `meta_webauthn_credentials`, `meta_webauthn_ceremonies`. Có `.down.sql`. Chưa có endpoint WebAuthn nào.
  `identity.MFAEnabled` nay tính cả khoá WebAuthn; thêm `identity.SecondFactorsOf`, `EnsureRecoveryCodes`, `PruneRecoveryCodes`;
  `DisableMFA` xoá mọi yếu tố thứ hai. Với người dùng TOTP hiện có, hành vi không đổi.

## [1.0.0] - 2026-12-11

Bản ổn định đầu tiên. Từ đây các bề mặt trong `compatibility.md` (REST API, metadata, Go API tầng 1, lược đồ DB, cấu hình, hợp đồng giữa
dịch vụ) theo SemVer. Bản `v0.1.0` cũ là thời Rust và không liên quan; không có đường nâng cấp từ nó.

### Nền tảng

- **Thực thể khai báo bằng metadata**: field có kiểu gốc (mỗi field một cột, không còn `data jsonb`), list view, workflow, action khai báo
  (`record`/`entity`), scope, audit theo thực thể; một DSL (`pkg/metadata/dsl.go`) và một đường đăng ký (`metadata.SubmitEntity`).
- **REST/JSON**: `/api/{entity}` (list, `ids`, get, tạo, PATCH, xoá, transition, `aggregate`), `limit/sort/cursor/offset/withTotal/search/
  listView/jql/fields/expand`; action `POST /api/{entity}[/{id}]/actions/{action}`; mô tả OpenAPI ở `/metadata/openapi.json` và
  `/metadata/api.json`, cả hai được ghim bằng golden test. Bộ lọc không được phép là 400, không bị bỏ qua.
- **Quyền**: RBAC mặc định từ chối ở mức thực thể, chính sách theo field và bản ghi, vai trò gắn với một tập tài nguyên (scope), tài nguyên
  không thuộc thực thể, OAuth scope; vai trò luôn đọc lại từ DB.
- **Audit**: chuỗi băm chống giả mạo, ghi nguyên tử qua outbox, tìm kiếm và xuất CSV/JSON, partition theo tháng do mọi tiến trình
  có audit drain giữ (`app.Run`, `outbox-publisher`, `cron-scheduler`).
- **Sự kiện**: outbox trong cùng transaction, `outbox-publisher` đẩy sang RabbitMQ; `pkg/events` là nơi duy nhất biết topic và payload.
- **Cron**: lượt chạy được claim bằng lease, ít nhất một lần; webhook, email, workflow.
- **Danh tính**: phiên có `sid` và thu hồi phía máy chủ, giới hạn phiên đồng thời, TOTP (bí mật được niêm phong khi có
  `SECRETS_ENCRYPTION_KEYS`), API key và tài khoản dịch vụ, SSO OIDC/SAML, SCIM 2.0, chủ workspace và khôi phục, truy cập hỗ trợ có thời hạn.
- **Tenancy**: một DB một tenant, tenant chỉ là khoá định tuyến; `app.Options.Registry` và `app.Options.Lifecycle` là hai điểm cắm cho dịch vụ
  tenancy (ví dụ `tenant-manager`); sản phẩm một DB dùng `SingleDatabase`.
- **Bí mật**: nhiều credential có tên, hai nơi lưu (DB mã hoá AES-256-GCM hoặc kho ngoài Vault/OpenBao/AWS/GCP).
- **Thực thể ảo** (`pkg/virtual`) cho dữ liệu nằm ngoài Postgres; **bootstrap** vai trò, quyền và tài khoản đầu tiên (chỉ thêm).
- **Migration do người chạy**: `app.Run` không bao giờ đổi schema, chỉ kiểm; `migrate generate/up/down/status/baseline`.

### Đã bỏ so với các bản trước 1.0 (không còn trong API)

GraphQL và gRPC (chỉ còn HTTP/JSON); cột `tenant_id` trong mọi bảng nền tảng và thực thể; tầng cấu hình `platform` trong DB và
`/platform/config*`; bảng đăng ký tenant (`meta_tenants`); cổng và tên miền `platform-admin` trong lõi; bộ nhớ đệm chính sách
(`pkg/permission/cache`), `eventbus.HandlerRegistry`, `action.Gated`, helper đăng nhập OAuth2 của `pkg/auth/sso`,
`reconciler.RunMigration` và quarantine; cổng chuyển tenant (`switch-tenant`).

### Đổi tên đáng chú ý

`web.Record`, `RecordWith`, `Collection`, `CollectionWith` thành `RecordAction`, `RecordActionWith`, `CollectionAction`,
`CollectionActionWith`; `pkg/crud` thành `pkg/action`; `pkg/internal/httpapi` hợp vào `pkg/web`; lỗi của lifecycle dùng chung
`tenancy.ErrWrongState`.

### Bảo mật

Go tối thiểu 1.26.12 (sửa lỗ hổng thư viện chuẩn và `x/net`); `etree` 1.7.1; cookie phiên `Secure` theo mặc định; đếm lần thử mật khẩu trước khi
so; đăng nhập SAML/OIDC gắn với trình duyệt đã bắt đầu; mọi `EntityAction` phải khai báo `Requires`, `Roles` hoặc `AnyMember`.
