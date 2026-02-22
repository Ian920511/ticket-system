# Code Review — Critical Issues

以生產環境標準進行的 code review。

---

## Issue 1 — 任何人都能自封 admin 角色

### 問題
`POST /register` 的 request body 接受 `"role"` 欄位，且邏輯允許 `"admin"` 直接通過：

```go
// internal/http/auth_handler.go（修復前）
role := req.Role
if role != "admin" && role != "user" {
    role = "user"
}
```

攻擊者只需在註冊時傳入 `{"role":"admin"}` 即可取得完整管理員權限。

### 原因
角色提升是高權限操作，不應由使用者自行指定。`admin` 角色應由系統管理員在 DB 層級手動指派，或透過另一條受保護的升權路由。

### 解法
移除 `RegisterRequest` 中的 `role` 欄位，handler 一律傳入 `"user"`，消除使用者自我提升的可能性。

```go
// internal/http/auth_handler.go（修復後）
_, err = h.repo.CreateUser(r.Context(), email, string(hashed), "user")
```

---

## Issue 2 — 被封鎖的 Admin 仍可存取所有管理路由

### 問題
Admin 路由群組只套用了 `RequireAuth`（驗證 JWT）和 `RequireAdmin`（驗證 role），但缺少 `RequireActive`（驗證帳號未被封鎖）：

```go
// cmd/api/main.go（修復前）
r.Group(func(r chi.Router) {
    r.Use(appmiddleware.RequireAuth(cfg.JWTSecret))
    r.Use(appmiddleware.RequireAdmin)
    // ... admin routes
})
```

已封鎖的 admin 仍持有有效 JWT，可以正常建立活動、封鎖其他用戶。

### 原因
`RequireActive` 每次請求都向 DB 查詢帳號狀態，不依賴 JWT 內容（JWT 中不含 status）。admin 路由遺漏此中介層，導致封鎖機制對 admin 無效。

### 解法
在 admin route group 的 `RequireAdmin` 之前插入 `RequireActive`：

```go
// cmd/api/main.go（修復後）
r.Group(func(r chi.Router) {
    r.Use(appmiddleware.RequireAuth(cfg.JWTSecret))
    r.Use(appmiddleware.RequireActive(userRepo))
    r.Use(appmiddleware.RequireAdmin)
    // ... admin routes
})
```

---

## Issue 3 — activityID 從 int64 靜默截斷為 int

### 問題
`ReservationHandler` 使用 `int64` 接收 `activity_id`，但 `ReservationService` 內部介面和 `ReservationRepo.CreateReservation` 都使用 `int`，呼叫時強制轉型：

```go
// internal/service/reservation_service.go（修復前）
id, err := s.reservationRepo.CreateReservation(ctx, int(activityID), userID, s.reservationTTL)
```

### 原因
在 32-bit 環境下，或當 `activityID > math.MaxInt32` 時，`int(activityID)` 會截斷成錯誤的整數值，導致操作到錯誤的 activity 而不產生任何錯誤。即便實際 ID 目前很小，型別不一致是 API 的破壞，且增加未來擴展的隱患。

### 解法
將整條呼叫鏈統一為 `int64`：

```go
// internal/service/reservation_service.go（修復後）
type reservationRepository interface {
    CreateReservation(ctx context.Context, activityID int64, ...) (uuid.UUID, error)
    // ...
}
// 移除 int() 轉型，直接傳入
id, err := s.reservationRepo.CreateReservation(ctx, activityID, userID, s.reservationTTL)

// internal/repository/reservation_repo.go（修復後）
func (r *ReservationRepo) CreateReservation(ctx context.Context, activityID int64, ...) (uuid.UUID, error)
```

---

## Issue 4 — ConfirmReservation 無法區分「找不到」、「不屬於此用戶」、「已過期」

### 問題
`ConfirmReservation` 的 UPDATE 語句包含多個 WHERE 條件（`id`、`user_id`、`status = 'active'`、`expires_at > now()`），當沒有任何列被更新時一律回傳 `ErrReservationExpired`：

```go
// internal/repository/reservation_repo.go（修復前）
if err == sql.ErrNoRows {
    return appErr.ErrReservationExpired  // 所有失敗情境都映射到同一個錯誤
}
```

這導致三個問題：
1. 用戶嘗試 confirm 別人的 reservation → 得到 410 Gone（語意錯誤，應為 403）
2. 用戶可透過 HTTP status 推斷 reservation 是否存在（資訊洩漏）
3. 不存在的 reservation ID → 得到 410 Gone（應為 404）

### 原因
單一 UPDATE 的 `RowsAffected() == 0` 無法區分是哪個 WHERE 條件不符。必須用額外查詢診斷失敗原因。

### 解法
當 UPDATE 返回 no rows 時，在同一 transaction 內執行診斷 SELECT，再根據結果回傳對應錯誤：

```go
// internal/repository/reservation_repo.go（修復後）
if err == sql.ErrNoRows {
    var ownerID uuid.UUID
    var status string
    diagErr := tx.QueryRowContext(ctx,
        `SELECT user_id, status FROM reservations WHERE id = $1`,
        reservationID,
    ).Scan(&ownerID, &status)

    if diagErr == sql.ErrNoRows {
        return appErr.ErrReservationNotFound  // 404
    }
    if diagErr != nil {
        return diagErr
    }
    if ownerID != userID {
        return appErr.ErrForbidden            // 403
    }
    return appErr.ErrReservationExpired       // 410（過期或已確認）
}
```

對應的 handler 也更新處理新的錯誤類型：

| Error                    | HTTP Status   |
|--------------------------|---------------|
| `ErrReservationNotFound` | 404 Not Found |
| `ErrForbidden`           | 403 Forbidden |
| `ErrReservationExpired`  | 410 Gone      |
| `ErrSoldOut`             | 409 Conflict  |

---

## Issue 5 — HTTP Server 缺少 Timeout 設定

### 問題
`http.Server` 未設定任何 timeout，三個欄位均為零值（無限等待）：

```go
// cmd/api/main.go（修復前）
srv := &http.Server{
    Addr:    cfg.ServerAddr,
    Handler: r,
}
```

攻擊者可以超慢速度傳送請求（Slowloris 攻擊），持續佔用連線直到系統資源耗盡。

### 原因
`net/http` 預設不設定任何 timeout。缺少 `ReadTimeout` 代表可以任意拖延 request header / body 傳送；缺少 `WriteTimeout` 代表可以任意拖延讀取 response body；缺少 `IdleTimeout` 代表 keep-alive 連線永不關閉。

### 解法
在 `config.go` 新增三個欄位並給予安全預設值，`main.go` 的 API server 及 metrics server 皆套用：

```go
// internal/config/config.go（修復後）
ReadTimeout:  30 * time.Second  // SERVER_READ_TIMEOUT
WriteTimeout: 60 * time.Second  // SERVER_WRITE_TIMEOUT
IdleTimeout:  120 * time.Second // SERVER_IDLE_TIMEOUT

// cmd/api/main.go（修復後）
srv := &http.Server{
    Addr:         cfg.ServerAddr,
    Handler:      r,
    ReadTimeout:  cfg.ReadTimeout,
    WriteTimeout: cfg.WriteTimeout,
    IdleTimeout:  cfg.IdleTimeout,
}
```

---

## Issue 6 — `GET /users/me` 回傳已過期的 Reservation

### 問題
`/users/me` 的 active reservations 查詢只篩選 `status = 'active'`，未篩選 `expires_at > now()`：

```sql
-- internal/http/user_handler.go（修復前）
WHERE user_id = $1 AND status = 'active'
```

過期但尚未被 cleanup service 清除的 reservation 會出現在回應中，使用者看到「有效」的預約實際上已無法 confirm。

### 原因
Cleanup service 是背景批次清理，有時間差（最長 `CLEANUP_INTERVAL`，預設 5 秒）。前端若依賴此 API 判斷 reservation 有效性，會在這段時間內得到錯誤資料，導致使用者嘗試 confirm 時卻收到 410 Gone。

### 解法
SQL 加上即時過期判斷：

```sql
-- internal/http/user_handler.go（修復後）
WHERE user_id = $1 AND status = 'active' AND expires_at > now()
```

---

## Issue 7 — Auth Middleware 錯誤回應 Content-Type 不一致

### 問題
`RequireAuth` 使用標準庫 `http.Error()` 回傳錯誤，導致 Content-Type 為 `text/plain`，與其他 handler 回傳的 `application/json` 不一致：

```go
// internal/http/middleware/auth.go（修復前）
http.Error(w, "missing authorization header", http.StatusUnauthorized)
// → Content-Type: text/plain; charset=utf-8
// → body: "missing authorization header\n"
```

客戶端若統一用 JSON 解析回應，遇到 401/403 會直接失敗。

### 原因
`http.Error` 固定設定 `Content-Type: text/plain; charset=utf-8`，無法覆蓋。必須手動設定 header 再寫 body。

### 解法
新增 `writeJSONError` helper，統一回傳 JSON 格式的錯誤：

```go
// internal/http/middleware/auth.go（修復後）
func writeJSONError(w http.ResponseWriter, msg string, code int) {
    w.Header().Set("Content-Type", "application/json")
    w.WriteHeader(code)
    fmt.Fprintf(w, `{"error":%q}`, msg)
}
// 所有 http.Error(...) 替換為 writeJSONError(...)
```

---

## Issue 8 — 缺少 Request Body 大小限制

### 問題
所有接受 body 的路由皆未限制 payload 大小，client 可傳送任意大小的 JSON body：

```go
// internal/http/reservation_handler.go（修復前）
json.NewDecoder(r.Body).Decode(&req)  // r.Body 無限制
```

攻擊者可傳送 GB 級別的 body，造成記憶體耗盡 (OOM) 或觸發 GC 壓力影響可用性。

### 原因
`net/http` 不會自動限制 request body 大小，需主動套用 `http.MaxBytesReader`。

### 解法
新增 `MaxBodySize` middleware（預設 1 MB），全域套用於 chi router；並在 `decodeJSON` helper 中偵測 `*http.MaxBytesError` 回傳 413：

```go
// internal/http/middleware/body.go（新增）
func MaxBodySize(maxBytes int64) func(http.Handler) http.Handler {
    return func(next http.Handler) http.Handler {
        return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
            r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
            next.ServeHTTP(w, r)
        })
    }
}

// internal/http/respond.go（新增 decodeJSON helper）
func decodeJSON(w http.ResponseWriter, r *http.Request, v any) error {
    if err := json.NewDecoder(r.Body).Decode(v); err != nil {
        var maxBytesErr *http.MaxBytesError
        if errors.As(err, &maxBytesErr) {
            writeError(w, "request body too large", http.StatusRequestEntityTooLarge)
        } else {
            writeError(w, "invalid request body", http.StatusBadRequest)
        }
        return err
    }
    return nil
}
```

可透過環境變數 `MAX_BODY_BYTES` 調整限制（預設 `1048576`）。

---

## Issue 9 — `reservations.activity_id` 型別為 INT 而非 BIGINT

### 問題
`activities.id` 使用 `BIGSERIAL`（64-bit），但 `reservations.activity_id` 建表時宣告為 `INT`（32-bit）：

```sql
-- migrations/20260205170922_create_reservations_table.sql（修復前）
activity_id INT NOT NULL,
CONSTRAINT fk_reservations_activity FOREIGN KEY (activity_id) REFERENCES activities(id)
```

activity ID 超過約 21 億後，外鍵插入即會失敗。Go 層已全面使用 `int64`，schema 卻沒有跟上。

### 原因
原始 migration 直接沿用 `INT`，之後的重構只修正了程式碼層的型別，未補對應的 schema migration。

### 解法
新增 migration 執行型別升級：

```sql
-- migrations/20260222000004_fix_activity_id_bigint.sql
ALTER TABLE reservations ALTER COLUMN activity_id TYPE BIGINT;
```

---

## Issue 10 — Handler 中的 Context 型別斷言無 Comma-Ok 保護

### 問題
`GetMe`、`CreateReservation`、`ConfirmReservation` 三個 handler 直接對 context value 做型別斷言，沒有使用 comma-ok pattern：

```go
// 修復前（user_handler.go, reservation_handler.go）
user := r.Context().Value(httpmw.UserContextKey).(httpmw.AuthenticatedUser)
```

若 `RequireAuth` middleware 因任何原因未能注入 user（middleware 順序誤動、未來新增未受保護的路由等），此處直接 **panic**，產生 500 並在 log 中洩漏 stack trace。

### 原因
Go 的直接型別斷言在 value 為 `nil` 或型別不符時會 panic；只有 comma-ok 形式才是安全的。

### 解法
改用 comma-ok，不存在時回傳 401：

```go
// 修復後
user, ok := r.Context().Value(httpmw.UserContextKey).(httpmw.AuthenticatedUser)
if !ok {
    writeError(w, "unauthorized", http.StatusUnauthorized)
    return
}
```

---

## Issue 11 — Email 驗證過於寬鬆

### 問題
`validator.Email` 只檢查字串中是否含有 `@`，`a@`、`@example.com`、`@@` 等格式均可通過：

```go
// internal/validator/validator.go（修復前）
if !strings.Contains(s, "@") {
    return "", ErrInvalidEmail
}
```

無效 email 被儲存至 DB，後續密碼重設、通知等功能無法寄送。

### 原因
早期快速實作只做了最基礎的格式檢查，未使用標準函式庫的 email 解析器。

### 解法
改用 `net/mail.ParseAddress`，符合 RFC 5321/5322：

```go
// internal/validator/validator.go（修復後）
addr, err := mail.ParseAddress(s)
if err != nil {
    return "", ErrInvalidEmail
}
return addr.Address, nil
```

---

## Issue 12 — Login 將 DB 錯誤誤報為 401 Unauthorized

### 問題
`Login` handler 對 `GetUserByEmail` 的所有錯誤一律回傳 401，包括資料庫當機的情況：

```go
// internal/http/auth_handler.go（修復前）
user, err := h.repo.GetUserByEmail(r.Context(), email)
if err != nil {
    writeError(w, "invalid credentials", http.StatusUnauthorized)
    return
}
```

資料庫故障時監控收到的是大量 401，難以與真實的認證失敗區分，基礎設施告警無法及時觸發。

### 原因
為了避免洩漏帳號是否存在的資訊，統一回傳 401 是正確的安全考量，但應只對「找不到使用者」這個特定錯誤這樣做，其餘 DB 錯誤應回傳 500。

### 解法
區分錯誤類型：

```go
// internal/http/auth_handler.go（修復後）
if err != nil {
    if errors.Is(err, appErr.ErrUserNotFound) {
        writeError(w, "invalid credentials", http.StatusUnauthorized)
    } else {
        h.logger.ErrorContext(r.Context(), "get user failed during login", "error", err)
        writeError(w, "internal error", http.StatusInternalServerError)
    }
    return
}
```

---

## Issue 13 — `orders` 表缺少 `user_id` 索引

### 問題
`GET /users/me` 查詢使用者的所有訂單：

```sql
SELECT o.id, o.activity_id, o.created_at FROM orders WHERE o.user_id = $1
```

`orders.user_id` 欄位沒有索引，每次請求都做全表掃描（O(n)）。

### 原因
加入 `user_id` 欄位的 migration 只為 `reservations` 新增了 partial unique index，遺漏了 `orders` 表的查詢索引。

### 解法
```sql
-- migrations/20260222000005_add_orders_user_id_index.sql
CREATE INDEX idx_orders_user_id ON orders (user_id);
```

---

## Issue 14 — `activities` 表寫入廢棄欄位 `remaining_tickets`

### 問題
`CreateActivity` 的 INSERT 仍寫入 `remaining_tickets`，但系統已改用 `total_tickets - confirmed_tickets - active_reservations` 計算可售票數，此欄位永不被讀取：

```go
// internal/repository/activity_repo.go（修復前）
INSERT INTO activities (name, total_tickets, remaining_tickets, confirmed_tickets, active_reservations)
VALUES ($1, $2, $2, 0, 0)
```

混淆開發者對欄位用途的理解，且欄位為 `NOT NULL`，無法在不修改 INSERT 的情況下直接 DROP。

### 原因
引入 `confirmed_tickets` + `active_reservations` 設計時，未清理舊的 `remaining_tickets` 欄位。

### 解法
新增 migration DROP 該欄位及其 constraint，並從 INSERT 中移除：

```sql
-- migrations/20260222000006_drop_remaining_tickets.sql
ALTER TABLE activities DROP CONSTRAINT IF EXISTS remaining_tickets_non_negative;
ALTER TABLE activities DROP COLUMN remaining_tickets;
```

---

## Issue 15 — `OrderHandler` 與 `OrderService` 為廢棄程式碼

### 問題
`internal/http/order_handler.go` 從未在 `main.go` 中註冊路由，且其 `CreateOrder` 呼叫硬寫了 `uuid.Nil` 作為 userID：

```go
// internal/http/order_handler.go（修復前）
reservationID, err := h.svc.CreateOrder(r.Context(), req.ActivityID, uuid.Nil)
//                                                                    ↑ 無 owner
```

若未來有人不察接上路由，會建出沒有擁有者的訂單，且 `OrderService` 本身也從未被實體化。

### 原因
早期設計留下的未完成功能，訂單建立邏輯已整合至 `ReservationService.ConfirmReservation`，此路徑已成死碼。

### 解法
刪除 `internal/http/order_handler.go` 及 `internal/service/order_service.go`。
