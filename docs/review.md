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
