# Prometheus Metrics 驗證指南

> **語言說明**：本文件刻意採繁體中文撰寫（沿用 `docs/slo.md` 的語言慣例），與 `docs/`
> 目錄下其餘文件（`decisions.md`／`runbook.md`／`experiments.md`，皆為英文）不同——這是刻意的
> 落差，不是遺漏。

Metrics server 預設跑在 `:9090`，可透過 `METRICS_ADDR` 環境變數覆蓋。
API server 在 `:8080`。確認兩個服務都啟動後再執行以下指令。

---

## 前置：啟動服務

```bash
cd /ticket-system

docker compose up -d

# 確認 api 已就緒
curl -s http://localhost:8080/readyz
```

---

## 8-1 查看所有 metrics

```bash
curl -s http://localhost:9090/metrics | head -80
```

---

## 8-2 HTTP 請求 metrics

```bash
curl -s http://localhost:9090/metrics | grep 'http_requests_total'
```

發送幾個請求後的預期輸出：

```
http_requests_total{method="POST",path="/v1/reservations",status_code="201"} 3
http_requests_total{method="POST",path="/v1/reservations/{id}/confirm",status_code="200"} 2
http_requests_total{method="POST",path="/v1/reservations",status_code="409"} 1
```

```bash
# 請求延遲 histogram
curl -s http://localhost:9090/metrics | grep 'http_request_duration_seconds'

# 回應大小 histogram
curl -s http://localhost:9090/metrics | grep 'http_response_size_bytes'

# 當下正在處理的請求數量（簡單 gauge，無 label）
curl -s http://localhost:9090/metrics | grep 'http_requests_in_flight'

# 被 rate limiter 拒絕的請求數（按 path 分）
curl -s http://localhost:9090/metrics | grep 'http_rate_limited_requests_total'
```

> **注意**：`path` label 使用 chi 路由 pattern（例如 `/reservations/{id}/confirm`），
> 不是實際 URL 中的 UUID，避免 label 數量爆炸（high cardinality）。

---

## 8-3 Queue metrics

```bash
curl -s http://localhost:9090/metrics | grep -E '^queue_'
```

預期輸出：

```
queue_depth 0
queue_enqueue_total{result="queue_closed"} 0
queue_enqueue_total{result="queue_full"} 0
queue_enqueue_total{result="success"} 5
queue_wait_duration_seconds_bucket{le="0.001"} 4
queue_wait_duration_seconds_sum 0.045
queue_wait_duration_seconds_count 5
```

| Metric | 說明 |
|---|---|
| `queue_depth` | 目前排隊等待中的 token 數量 |
| `queue_enqueue_total{result="success"}` | 成功進入隊列的次數 |
| `queue_enqueue_total{result="queue_full"}` | 隊列滿、被拒絕的次數 |
| `queue_enqueue_total{result="queue_closed"}` | Server 關閉時被拒絕的次數 |
| `queue_wait_duration_seconds` | 從 Enqueue 到輪到自己（WaitTurn 回傳）的時間分布。語意註記：2026-07-10 舊 dispatcher queue 退役後，「輪到自己」= ZSET admission（rank 與全域在製數皆 < W），不再是 dispatcher 發訊；指標名稱與標籤不變，但跨退役日比較直方圖時應知道分母行為不同（見 Decision 26 Addendum） |

---

## 8-4 Reservation 生命週期 metrics

```bash
curl -s http://localhost:9090/metrics | grep -E '^reservation_'
```

預期輸出：

```
reservation_create_total{result="error"} 0
reservation_create_total{result="queue_closed"} 0
reservation_create_total{result="queue_full"} 2
reservation_create_total{result="queue_timeout"} 0
reservation_create_total{result="sold_out"} 1
reservation_create_total{result="success"} 4
reservation_confirm_total{result="error"} 0
reservation_confirm_total{result="expired"} 1
reservation_confirm_total{result="drift"} 0
reservation_confirm_total{result="success"} 3
reservation_cancel_total{result="already_cancelled"} 0
reservation_cancel_total{result="already_confirmed"} 0
reservation_cancel_total{result="error"} 0
reservation_cancel_total{result="expired"} 0
reservation_cancel_total{result="success"} 1
reservation_expired_total 2
```

```bash
# Checkout（R-10）結果分布
curl -s http://localhost:9090/metrics | grep 'checkout_total'
```

```
checkout_total{result="already_cancelled"} 0
checkout_total{result="already_confirmed"} 0
checkout_total{result="banned"} 0
checkout_total{result="error"} 0
checkout_total{result="expired"} 0
checkout_total{result="forbidden"} 0
checkout_total{result="not_found"} 0
checkout_total{result="provider_error"} 0
checkout_total{result="idempotency_conflict"} 0
checkout_total{result="success"} 1
```

```bash
# Payment webhook（R-11）結果分布
curl -s http://localhost:9090/metrics | grep 'webhook_events_total'
```

```
webhook_events_total{result="amount_mismatch"} 0
webhook_events_total{result="duplicate_payment"} 0
webhook_events_total{result="error"} 0
webhook_events_total{result="invalid_signature"} 0
webhook_events_total{result="no_op"} 0
webhook_events_total{result="replay"} 0
webhook_events_total{result="success"} 1
webhook_events_total{result="unknown_event_type"} 0
```

```bash
# Cleanup service 每 tick 過期的數量分布
curl -s http://localhost:9090/metrics | grep 'cleanup_expired_per_run'

# CleanupService 修正 counter drift 的次數
curl -s http://localhost:9090/metrics | grep 'counter_drift_reconcile_total'

# CleanupService 每 tick 耗時分布（OTel 新增）
curl -s http://localhost:9090/metrics | grep 'cleanup_tick_duration_seconds'

# CleanupService tick 結果計數（ok / timeout）
curl -s http://localhost:9090/metrics | grep 'cleanup_tick_total'
```

| Metric | 說明 |
|---|---|
| `reservation_create_total{result="success"}` | 成功建立預約 |
| `reservation_create_total{result="sold_out"}` | 票已售完（建立時） |
| `reservation_create_total{result="queue_full"}` | 隊列滿（429） |
| `reservation_create_total{result="queue_timeout"}` | 等待逾時（408） |
| `reservation_confirm_total{result="success"}` | 成功確認預約 |
| `reservation_confirm_total{result="expired"}` | 預約已過期（410） |
| `reservation_confirm_total{result="drift"}` | 確認時偵測到 stock counter drift（500） |
| `reservation_cancel_total{result="success"}` | 成功取消預約（204） |
| `reservation_cancel_total{result="already_confirmed"}` | 嘗試取消已確認的預約（409） |
| `reservation_cancel_total{result="expired"}` | 嘗試取消已過期的預約（410） |
| `reservation_cancel_total{result="already_cancelled"}` | 重複取消（410） |
| `reservation_expired_total` | Cleanup service 累計過期總數 |
| `checkout_total{result="success"}` | Checkout 成功，已建立/取得 pending_payment 訂單並取得付款 intent（201） |
| `checkout_total{result="provider_error"}` | Checkout 的 DB 步驟成功，但付款 provider 呼叫失敗（502） |
| `checkout_total{result="idempotency_conflict"}` | `Idempotency-Key` 已被其他訂單使用（409） |
| `webhook_events_total{result="success"}` | Webhook 事件已記錄且訂單狀態成功轉移 |
| `webhook_events_total{result="replay"}` | 重放事件（`provider_payment_id` 已存在），冪等 no-op |
| `webhook_events_total{result="no_op"}` | 事件已記錄但訂單未轉移（前置狀態不符，如亂序事件） |
| `webhook_events_total{result="invalid_signature"}` | 簽章驗證失敗（400） |
| `webhook_events_total{result="unknown_event_type"}` | 未知事件類型，已確認收到（200 no-op） |
| `webhook_events_total{result="amount_mismatch"}` | 事件金額與 `orders.amount_cents` 不符，**已拒絕且未轉態**（400）。非零即代表金流對帳出現落差：對方可能已收款而我方訂單仍停在 `pending_payment`，需人工調查。刻意 fail closed，見 `payment_repo.go` 的金額檢查註解 |
| `webhook_events_total{result="duplicate_payment"}` | 訂單已有一筆成功付款，第二筆不同的成功付款**已拒絕且未轉態**（409）。非零代表真的發生重複扣款：錢已經被收兩次，只能靠 provider 端對帳處理。由 `idx_payments_order_succeeded` 唯一索引攔下 |
| `cleanup_expired_per_run` | 每次 cleanup tick 的過期數量分布 |
| `cleanup_tick_duration_seconds` | 每次 cleanup tick 的實際耗時（histogram） |
| `cleanup_tick_total{result="ok"}` | cleanup tick 正常完成次數 |
| `cleanup_tick_total{result="timeout"}` | cleanup tick 因 runTimeout 逾時次數 |
| `counter_drift_reconcile_total` | CleanupService 偵測到 counter drift 後自動修正的次數 |
| `counter_reconcile_failed_total` | counter 修正被 CHECK constraint 拒絕的活動數（實際列數本身違反庫存不變量，需人工介入，activity_id 見 ERROR log；對應告警 `StockCounterReconcileFailed`，見 runbook §17） |

---

## 8-5 DB 連線池 metrics

```bash
curl -s http://localhost:9090/metrics | grep -E '^db_connections'
```

預期輸出：

```
db_connections_idle 1
db_connections_in_use 0
db_connections_open 1
db_connections_waited_total 0
db_connection_wait_duration_seconds_total 0
```

> 這些數值由背景 goroutine 每 15 秒從 `db.Stats()` 更新一次。

---

## 8-6 Go runtime metrics（自動收集）

```bash
# goroutine 數量
curl -s http://localhost:9090/metrics | grep 'go_goroutines'

# 記憶體使用
curl -s http://localhost:9090/metrics | grep 'go_memstats_alloc_bytes '

# GC 次數
curl -s http://localhost:9090/metrics | grep 'go_gc_duration_seconds_count'
```

---

## 8-7 一次查看所有關鍵指標

```bash
curl -s http://localhost:9090/metrics | grep -E \
  'http_requests_total|http_requests_in_flight|queue_depth|queue_enqueue_total|reservation_create_total|reservation_confirm_total|reservation_cancel_total|reservation_expired_total|cleanup_expired_per_run|cleanup_tick_duration_seconds_count|cleanup_tick_total|db_connections_open|db_connections_in_use'
```

---

## 8-8 Auth metrics（R-15／R-26）

```bash
curl -s http://localhost:9090/metrics | grep -E '^auth_'
```

預期輸出：

```
auth_status_cache_total{result="hit"} 12
auth_status_cache_total{result="miss"} 3
auth_refresh_rotation_total{result="rotated"} 2
auth_refresh_rotation_total{result="reuse_detected"} 0
auth_refresh_rotation_total{result="banned"} 0
auth_refresh_rotation_total{result="invalid"} 1
auth_refresh_revocation_total{reason="ban"} 0
auth_refresh_revocation_total{reason="demotion"} 0
auth_refresh_revocation_total{reason="logout"} 1
```

| Metric | 說明 |
|---|---|
| `auth_status_cache_total{result="hit"}` | `RequireActive`/`RequireAdmin` 共用的 auth-state cache（`AuthStateCache`）命中次數 |
| `auth_status_cache_total{result="miss"}` | 同一 cache 未命中、實際查詢 DB 的次數 |
| `auth_refresh_rotation_total{result="rotated"}` | `POST /v1/refresh` 成功換發新的 access/refresh token 對 |
| `auth_refresh_rotation_total{result="reuse_detected"}` | 偵測到已輪替過的 refresh token 被重放（可能遭竊訊號），已連坐撤銷該使用者所有 token |
| `auth_refresh_rotation_total{result="banned"}` | Refresh 時發現使用者已被停權，拒絕換發 |
| `auth_refresh_rotation_total{result="invalid"}` | 其餘拒絕原因（不存在、已撤銷、已過期）之統稱——為避免讓 client 分辨拒絕原因，這些原因對外一律回傳相同的 401，此 metric 也刻意不再細分（更細的分類只寫進 OTel span 的 `refresh.result` 屬性，供追蹤除錯用） |
| `auth_refresh_revocation_total{reason="ban"}` | 因 `BanUser` 撤銷 refresh token 的次數 |
| `auth_refresh_revocation_total{reason="demotion"}` | 因 `UpdateUserRole` 降級（admin→user）撤銷 refresh token 的次數 |
| `auth_refresh_revocation_total{reason="logout"}` | 因 `POST /v1/logout` 撤銷 refresh token 的次數 |

---

## 快速驗證清單

| 要確認的事項 | 指令 | 預期結果 |
|---|---|---|
| Metrics server 可達 | `curl -s http://localhost:9090/metrics \| head -5` | 含 `# HELP` 開頭行 |
| HTTP counter 有計數 | `grep http_requests_total` | 含 method/path/status_code label |
| Path label 使用 pattern | 同上 | `/reservations/{id}/confirm`，不是 UUID |
| Queue 有被使用 | `grep queue_enqueue_total` | `result="success"` > 0 |
| Reservation 建立成功 | `grep reservation_create_total` | `result="success"` > 0 |
| Reservation 取消 metric 存在 | `grep reservation_cancel_total` | 有 label 列出 |
| Cleanup tick 有執行 | `grep cleanup_tick_total` | `result="ok"` > 0 |
| DB 連線存在 | `grep db_connections_open` | 值 >= 1 |
| Go runtime 有收集 | `grep go_goroutines` | 值 > 0 |
| Refresh token 有被輪替 | `grep auth_refresh_rotation_total` | `result="rotated"` > 0（走過至少一次 `POST /v1/refresh`） |

---

## 相關文件

- Prometheus metrics 定義：`internal/metrics/metrics.go`
- HTTP metrics middleware：`internal/http/middleware/metrics.go`
- Queue metrics 裝飾器：`internal/queue/metrics_queue.go`
- DB 連線池收集器：`internal/metrics/collector.go`
- Metrics server 啟動設定：`cmd/api/main.go`
- Auth-state cache（R-15／R-26）：`internal/http/middleware/auth_state_cache.go`
- Refresh token 輪替/撤銷（R-26）：`internal/repository/refresh_token_repo.go`
