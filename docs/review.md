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
