# SLO 與 Error Budget

> **語言說明**：本文件刻意採繁體中文撰寫（沿用 `docs/roadmap.md` 的語言慣例），與 `docs/`
> 目錄下其餘文件（`decisions.md`／`runbook.md`／`experiments.md`，皆為英文）不同——這是刻意的
> 落差，不是遺漏。

## 0. 文件目的與定位

`docs/experiments.md` 累積了豐富的容量與延遲量測數據，`docs/decisions.md` 記錄了每個架構決策的
取捨，`docs/runbook.md` 說明系統怎麼跑、怎麼修——但整個專案沒有一句話講清楚「本服務對外承諾什
麼」。這份文件補上那句話：把散落在各處的量測數據收斂成幾個具體數字，作為對外的服務水準承諾，並
說明超出承諾時該怎麼辦。

本文件是 [roadmap.md](roadmap.md) R-25 項目的交付物，依賴 R-24（Alerting as code）已完成的
Prometheus/Alertmanager/Grafana 基礎設施。**這次交付只有 SLO 定義文件與 Prometheus recording
rules，不含新的告警規則或 Grafana 面板**——那是很自然的後續擴充，但這次刻意不做（見第 9 節）。

## 1. 名詞定義

- **SLI（Service Level Indicator）**：可量測的服務品質指標，例如「成功請求佔比」「p95 延遲」。
- **SLO（Service Level Objective）**：對某個 SLI 設定的目標值，例如「可用性 99.9%/月」。
- **Error Budget**：`1 - SLO 目標`。例如可用性目標 99.9%，error budget 就是 0.1%——這是「允許
  失敗的額度」，不是要極力避免的意外。
- **Burn Rate**：目前的失敗速度相對於「均勻燒完整月 budget」所需速度的倍數。Burn rate = 1 代表
  正好會在月底燒完 budget；burn rate = 6 代表照這個速度會在 5 天內燒完整月額度。公式：
  `burn_rate = (1 - 觀測到的好比率) / (1 - SLO 目標)`。

## 2. 範圍

| 端點 | 是否有 SLO | 原因 |
|---|---|---|
| `POST /v1/reservations`（建立訂位） | 是 | roadmap R-25 明確點名，且是收入關鍵路徑 |
| `POST /v1/reservations/{id}/checkout`（結帳） | 是 | roadmap R-25 明確點名，收入關鍵路徑 |
| `GET /v1/activities`、`GET /v1/activities/{id}`（瀏覽） | 否 | 唯讀、非收入關鍵，roadmap 未點名 |
| `POST /v1/reservations/{id}/confirm`（確認）、取消、退款、webhook、admin 路由 | 否 | roadmap 未點名，目前也沒有對應的容量量測數據 |

量測期間：以自然月（30 天）為週期，對齊 roadmap 原文的「每月」用詞。

**Path label 對照**：Prometheus 的 `path` label 用的是 chi 路由 pattern，**含 `/v1` 前綴**
（`path="/v1/reservations"`、`path="/v1/reservations/{id}/checkout"`）——這點已對本機
docker-compose 的即時 `:9090/metrics` 輸出實測確認（登入、建立活動、建立訂位、checkout 全流程
跑一輪，直接讀 metrics 輸出）。`docs/observability-metrics.md:38-40` 文件裡的範例（無 `/v1` 前
綴）**已過時**，與目前程式行為不符，本文件與 recording rules 的 PromQL 一律以實測結果
（含前綴）為準；`observability-metrics.md` 的範例更新不在本次 R-25 範圍內，另行處理。

## 3. SLO 1：可用性（Availability）

| 端點 | 目標 | 「失敗」的定義 |
|---|---|---|
| `POST /v1/reservations` | **99.9%/月** | `reservation_create_total{result="error"}` |
| `POST /v1/reservations/{id}/checkout` | **99.9%/月** | `checkout_total{result=~"error\|provider_error"}` |

### 為什麼只算 `error`，不算 `sold_out`／`queue_full`／`already_purchased` 等

`reservation_create_total` 的 `result` 標籤包含 `success, sold_out, queue_full, queue_timeout,
queue_closed, already_in_queue, already_purchased, error` 八種結果。除了 `success` 和 `error`，
其餘六種都是系統正確回報了真實狀態（票賣完了、隊排滿了、已經買過了……），不是系統答錯或答不出
來。這與既有的 `HighErrorRate` 告警（`deploy/observability/prometheus/rules/alerts.yml:22-31`，
只算 5xx，不算 4xx）採同一套哲學：業務語意上的「拒絕」不算可用性失敗，只有系統真的無法給出正確
答案才算。`queue_full`／`queue_timeout`／`queue_closed` 另外算在第 5 節的佇列拒絕率預算裡。

`checkout_total` 把 `provider_error` 也算進失敗——這是一個判斷取捨，寫在這裡供未來檢討：目前
payment 是 mock-first（見 `decisions.md` 決策二），沒有真正的第三方依賴可以「原則上排除」，所以
先把它算進失敗。如果未來接上真正的金流服務商，`provider_error` 造成的失敗可能該獨立成另一條
budget（下游依賴掛掉，不完全是本服務的責任），屆時應該重新檢視這個決定。

### 量測出處與誠實但書

**主要證據**：`docs/experiments.md`「Legacy vs ZSET Queue A/B + Dual-Replica k6 — Phase 2 Done
Definition (R-14/R-18 closure)」實驗的 **Run 4**（`hotspot.js MODE=sellout`，400 位使用者搶
200 張票，2 個 replica）：

| 結果 | 數量 |
|---|---|
| 201 Created | 200（等於庫存數） |
| 409 Sold Out | 200（等於剩餘需求數） |
| 429 / 408 / 500 / hung（status 0） | **0 / 0 / 0 / 0** |

400 次迭代裡沒有任何一次真失敗——這是目前最乾淨、最貼近真實搶票情境（而非人為極限壓測）的可用性
證據。

**誠實但書一：零失敗樣本不等於統計上證明 99.9%。** N=400、0 次失敗，用 rule of three 估計，統計
上只能把真實失敗率的信賴上界約束在 ~0.75–0.9%（95% 信心水準），離「證明」0.1% 失敗率還有距離。
所以這裡的 99.9% 定位是**「有數據佐證方向、但屬於政策承諾」**，不是機械算出來的數字——跟
`docs/roadmap.md` R-22（備份與還原）完成註記把 RPO 定為「政策推導、非量測」是同一種誠實。真正驗
證這個目標,要靠第 6 節的 burn-rate recording rules 長期觀察真實流量。

**誠實但書二：不可引用同一份實驗的 Run 3 來佐證這個數字。** Run 3（同樣是 ZSET 雙 replica，但是
1,333 VU 的刻意飽和壓測）量到 `http_req_failed` 0.26%（2,772 次失敗）——乍看更「精確」，但
`experiments.md` 自己的但書講得很清楚：這些 500 幾乎全部是 `REQUEST_TIMEOUT`（10s）在交易中途
觸發，被誤映射成 500 而非乾淨的 408，是已知、已量化、尚未修的 **R-27（統一錯誤映射）** 缺口，不
是穩態服務品質的真實反映。用 Run 3 的數字來定可用性目標，等於拿「刻意讓系統過載」的行為當作「日
常服務水準」，方向是錯的。

**Checkout 的落差**：`loadtest/*.js` 全庫 grep「checkout」、`docs/experiments.md` 全文 grep
「checkout」都是**零命中**——checkout 端點從未被任何 k6 腳本呼叫過，完全沒有直接量測數據。這裡的
99.9% 目標是**架構類推＋政策一致性**：checkout 跟 create 一樣是單一 DB 交易界定的寫入路徑，而且
不經過排隊等待，理論上可用性不會比 create 差；用同一份文件、同一條標準，也讓兩個收入關鍵端點的
承諾維持一致。但這**不是獨立量測**，是已知落差，列在第 9 節。

**明確排除**：`docs/experiments.md` R-05 實驗（「Queue-Full Rejection Latency」）量到的舊資料**
不可用於本節**——那個實驗量的是「拒絕請求的延遲」而非「失敗率」，單位完全不同，而且量測對象是已
退役的 `RedisQueue`/`QUEUE_TIMEOUT` dispatcher（`docs/decisions.md` Decision 26 Addendum，
2026-07-10 與雙 replica 實驗同日刪除），跟現行的 `RedisZSetQueue` 無關。

## 4. SLO 2：延遲（Latency）

| 端點 | p95 目標 | p99 目標 |
|---|---|---|
| `POST /v1/reservations` | **< 500ms** | **< 1s** |
| `POST /v1/reservations/{id}/checkout` | < 500ms（類推） | < 1s（類推） |

### 範圍界定：延遲目標涵蓋整個請求（含排隊等待）

`http_request_duration_seconds` 量的是 handler 進入到回傳的完整耗時，`Enqueue`+`WaitTurn` 是這
段耗時的一部分，沒有辦法在 metric 層乾淨地把排隊等待切掉（`queue_wait_duration_seconds` 這個獨立
histogram 沒有 `path`/`method` label，沒辦法按端點 join 回去）。所以這裡明確決定：**延遲目標涵
蓋排隊等待**，因為那才是使用者實際感受到的耗時。

延遲 SLO 和第 5 節的佇列拒絕率預算是互補而非重疊的關係：佇列的設計目的（Decision 26）就是把超額
需求轉換成「拒絕」而不是讓每個人都變慢——正常尖峰下，佇列應該讓延遲維持在目標內；只有真正超出設
計容量時，佇列才應該開始拒絕請求，而不是讓所有人一起變慢。換句話說：**延遲 SLO 保障「被受理的請
求」的體驗，佇列拒絕率預算限制「有多少人在門口被擋下」**，兩者合起來才是完整的承諾。

### 量測出處與誠實但書

- **p95 < 500ms** ← `loadtest/smoke.js:22-25`（`thresholds: { http_req_duration: ['p(95)<500'] }`，
  CI 門檻，1 VU 近乎零競爭）。佐證（非直接證明，是不同端點）：Run 3 的 browse p95 = 483.9ms
  （`docs/experiments.md`，雙 replica、1,333 VU 下的讀取路徑）。
- **p99 < 1s** ← `loadtest/load.js:65-69` 的 `'http_request_duration{scenario:reservation_flow}':
  ['p(95)<1000']`。**誠實但書**：k6 腳本裡從來沒有字面上的 p99 斷言，這是目前最接近的既有代理數
  字（reservation_flow 情境的 p95 門檻），拿來當作 p99 目標的轉譯依據——這裡明講這個轉譯，不假裝
  是真的 p99 量測。
- **已知、未解決的落差**：Run 4（`hotspot.js MODE=sellout`，見第 3 節）量到
  `create_reservation p95 = 1.32s`（含合法的 `W=8` 排隊等待），**超過**這裡的 p99<1s 目標。這是
  一個真實搶票情境（400 人搶 200 張票，2:1 供需比）下量到的數字，不是壓測產物。列為待觀察／待調
  優項目（例如檢討 `QUEUE_ADMISSION_WINDOW`），**不應該悄悄放寬目標來配合這個數字**。
- Checkout 的延遲目標同樣是類推而來，且完全沒有量測基礎（跟第 3 節同一個 grep 結果：零命中）。
  第 6 節的 recording rules 會從部署當天開始收集 checkout 真實延遲數據，即使目前沒有實驗數據佐證
  這個數字。

## 5. SLO 3：佇列拒絕率預算（Queue Rejection Budget）

> Roadmap 原文只說要有「佇列拒絕率預算」，沒有給具體數字——這個目標值是這次交付時新訂的。

**目標：`POST /v1/reservations` 請求中，因佇列容量問題被拒絕（`queue_full`／`queue_timeout`／
`queue_closed`）的比例 ≤ 1%，衡量基準是「預期尖峰需求」。**

### 量測出處與誠實但書

- **主要證據**：Run 4（400 使用者搶 200 張票的真實搶票情境）——0/400 次迭代落在
  `queue_full`/`queue_timeout`/`queue_closed`，佔比 0%。跟第 3 節一樣有小樣本統計但書
  （rule of three ≈ 0.75–0.9% 信賴上界），所以 1% 這個目標刻意留了安全邊際，高於 Run 4 的乾淨
  結果，而不是直接拿 0% 當目標。
- **對照組，僅供說明用途、不作為目標依據**：Run 3（1,333 VU 刻意飽和壓測）的
  `queue_timeout` 結果 1,031 次，除以總嘗試次數（`4,077 created + 1,031 queue_timeout +
  1,740 error` = 6,848），約 **15%**。這個數字比目標高一個數量級，但這是刻意的：Run 3 是在測試
  「超出設計容量時系統會不會垮」，佇列在那個情境下本來就應該開始大量拒絕，把壓力擋在 DB 前面
  ——這是設計行為，不是違反預算。**1% 的目標只約束「預期尖峰」下的表現，不承諺「任意過載程度」下
  也要 ≤1%。**
- **明確排除**：R-05 實驗的「429 reject latency p99: 1.25s」不適用——量的是「拒絕延遲」而非「拒
  絕率」，單位不同；而且量測對象是已退役的 `RedisQueue`/`QUEUE_TIMEOUT`（見第 3 節說明），跟現行
  `RedisZSetQueue` 無關。

## 6. Burn Rate 與 Recording Rules

新增 `deploy/observability/prometheus/rules/recording-rules.yml`，透過 `prometheus.yml` 既有的
`rule_files: /etc/prometheus/rules/*.yml` glob 自動載入，不需改動任何現有設定；語法由
`make observability-check`／CI 的 promtool 步驟自動驗證。**這次只交付 recording rules，沒有新增
對應的 alert 規則**——`alerts.yml` 不變，燒 budget 太快目前不會自動觸發告警（見第 7 節）。

### 為什麼是 2 個時間窗（1h／6h），不是完整的 Google SRE 4-window 標準做法

業界常見的 multi-window multi-burn-rate 告警會用 4 個窗口（5m/1h 快燒、30m/6h 慢燒，外加 3 天）
配 6 條告警規則。這次刻意簡化成 1h／6h 兩個窗口，原因：(1) 這次只交付 recording rules、沒有要調
alert 的觸發門檻，完整的 4-window 機制目前沒有告警消費者；(2) 系統目前沒有真實生產流量（多半是
k6／手動 drill 產生的合成流量），5m 這種短窗口拿來算 burn rate 雜訊會很大（安靜的 5 分鐘裡出現 1
次錯誤，燒錢速度可能被誤判成很高）。既有的 5m 規則保留下來，但定位是「現況快照」，不餵給 burn
rate 計算。

### 規則名稱表

| 規則名稱 | 用途 |
|---|---|
| `slo:reservation_create:success_ratio5m` | create 成功率，5m 快照 |
| `slo:checkout:success_ratio5m` | checkout 成功率，5m 快照 |
| `slo:reservation_create:queue_rejection_ratio5m` | 佇列拒絕率，5m 快照 |
| `slo:reservation_create:latency_p95_5m` / `latency_p99_5m` | create 延遲，5m 快照 |
| `slo:checkout:latency_p95_5m` / `latency_p99_5m` | checkout 延遲，5m 快照（純觀察，見下方說明） |
| `slo:reservation_create:success_ratio1h` / `success_ratio6h` | create 成功率，1h／6h |
| `slo:reservation_create:availability_burnrate1h` / `burnrate6h` | create 可用性 burn rate |
| `slo:checkout:success_ratio1h` / `success_ratio6h` | checkout 成功率，1h／6h |
| `slo:checkout:availability_burnrate1h` / `burnrate6h` | checkout 可用性 burn rate |
| `slo:reservation_create:fast_ratio_1s_1h` / `fast_ratio_1s_6h` | create「≤1s 佔比」，1h／6h |
| `slo:reservation_create:latency_burnrate1h` / `burnrate6h` | create 延遲 burn rate |
| `slo:reservation_create:queue_rejection_ratio1h` / `ratio6h` | 佇列拒絕率，1h／6h |
| `slo:reservation_create:queue_rejection_burnrate1h` / `burnrate6h` | 佇列拒絕率 burn rate |

共 23 條規則。Burn rate 的算法有兩種，不能混用：
- 可用性／延遲：目標是「好比率」（99.9% 可用、99% 夠快），所以 burn rate =
  `(1 - 觀測到的好比率) / (1 - 目標)`。
- 佇列拒絕率：目標本身就是「壞比率」（≤1% 被拒絕），所以 burn rate = `觀測到的拒絕率 / 0.01`，
  不用 `1-x` 翻轉。

延遲 burn rate 只用 `<=1s` 這個目標算（對齊 p99<1s 那條線），沒有另外幫 p95<500ms 做 burn rate
——避免同一個 SLO 有兩條意義重疊的 burn-rate 曲線。

**Checkout 刻意沒有延遲 burn-rate 規則**：只給 5m 快照（純觀察、不斷言任何目標）。原因見第 4 節
——checkout 的延遲數字完全沒有量測基礎，如果直接複製 create 的 burn-rate 規則、換個 path label，
看起來像是嚴格把關，但驗證過的目標其實只有 create 那一份。之後如果要幫 checkout 補上，作法是複
製 `reservation_create` 那 4 條延遲 burn-rate 規則，把 `path` label 換成
`/v1/reservations/{id}/checkout`。

## 7. Error Budget 政策

可用性與延遲兩類 SLO 共享同一份月度 error budget 概念——當
`slo:reservation_create:availability_burnrate6h`、`slo:checkout:availability_burnrate6h`、
`slo:reservation_create:latency_burnrate6h` 任一項持續高於 1.0 超過 6 小時，代表照目前的燒錢速
度，整月的 budget 會在月底前燒完。一旦發生：

- `docs/roadmap.md` 中標示 P2／P3 的 feature 類項目暫停排入，優先處理讓 burn rate 回到 1.0 以下
  的工作。
- P0（正確性／信任相關）與能直接降低 burn rate 的 P1 修復**不受影響**，照常進行——凍結 P0 修復
  會自我矛盾。
- 佇列拒絕率預算燒完時，優先檢視是否為預期尖峰需求超出目前設計容量（如果是，考慮短期擴容或延後
  非緊急發版），而非放寬目標數字。

**這是文字政策，不是自動化閘門。** 這次交付只有 recording rules，沒有對應的 alert rule——「budget
是否燒完」目前需要人工查詢上述 recording rules 判定（Prometheus UI 或 `promtool query instant`）。
接上 Alertmanager、或串進 CI 讓燒完時自動擋 PR，是合理的後續工作，但不在這次 [P2][S] 範圍內。

## 8. 量測出處總表

| SLO 項目 | 目標 | 主要出處 | 誠實但書 |
|---|---|---|---|
| 可用性（create） | 99.9%/月 | `docs/experiments.md`「Dual-Replica k6」Run 4：400 users/200 tickets，0/400 真失敗 | 零失敗樣本統計上只約束到 ~0.75–0.9%（rule of three）；99.9% 是政策承諾非機械算出；不可引用同實驗 Run 3（R-27 誤映射污染） |
| 可用性（checkout） | 99.9%/月 | 無直接量測 | 架構類推＋政策一致性，`loadtest/*.js`／`experiments.md` grep「checkout」零命中 |
| 延遲 p95（create） | < 500ms | `loadtest/smoke.js:22-25` | 1 VU 近乎零競爭；Run 3 browse p95=483.9ms 為佐證但是不同端點 |
| 延遲 p99（create） | < 1s | `loadtest/load.js:65-69` reservation_flow `p(95)<1000` | k6 無字面 p99 斷言，這是轉譯代理數字；Run 4 實測 p95=1.32s 已超標，列為待觀察 |
| 延遲（checkout） | 類推自 create | 無直接量測 | 同可用性落差 |
| 佇列拒絕率預算 | ≤ 1%（預期尖峰） | Run 4：0/400（0%） | 留安全邊際；Run 3 飽和壓測下約 15% 僅供對照，非目標依據 |
| **明確排除** | — | R-05「429 reject latency p99: 1.25s」 | 已退役 `RedisQueue`/`QUEUE_TIMEOUT`（Decision 26 Addendum），單位（延遲非比率）與架構都不適用 |

## 9. 已知落差與後續工作

- **Checkout 完全沒有獨立量測**：可用性數字是架構類推，延遲數字連類推的基準都薄弱。最務實的後續
  工作是補一個 k6 checkout 情境（可仿照 `hotspot.js` 的搶票模式），這次刻意不做（避免把 [P2][S]
  的文件項目擴大成新的測試腳本開發工作）。
- **Run 4 的 create p95（1.32s，含排隊等待）已經超過 p99<1s 目標**：真實搶票情境下的數字比目標
  嚴格值還高，需要後續調優（例如 `QUEUE_ADMISSION_WINDOW`）或重新檢視目標本身是否合理。
- **R-27（統一錯誤映射）尚未修復**：目前飽和情境下量到的 `error` 比率是保守高估——`REQUEST_
  TIMEOUT` 被誤映射成 500 而非 408。R-27 修復後，預期可用性的實測數字會變好，不需要因此調高目
  標。
- **沒有告警**：燒 budget 太快目前不會自動通知任何人，第 7 節的政策完全靠人工查詢 recording
  rules 執行。下一步可以比照 `alerts.yml` 現有 8 條告警的模式（`promtool check rules` 實測確
  認，非文件轉述），加上 fast/slow burn 兩條告警。
- **沒有 Grafana 面板**：`slo:*` 系列的 23 條 recording rules 目前只能透過 Prometheus UI 或
  `promtool query` 查詢，沒有像既有兩個 dashboard（「API 黃金四訊號」「庫存與佇列健康」）一樣的
  視覺化面板。
- **佇列拒絕率預算的 1% 目標未經長期觀察驗證**：目前完全基於單次 Run 4 實驗設定，沒有跨時間、跨
  流量模式的驗證。
