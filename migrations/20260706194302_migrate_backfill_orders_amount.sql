-- +goose Up
-- +goose StatementBegin
-- Best-effort 回填：舊訂單沒有真實歷史價格，用該訂單所屬 activity 的「現在」
-- price_cents/currency 近似——這在本系統是安全的，因為 R-10（付款）還不存在，
-- 沒有任何一筆訂單真的處理過金流，這裡不是在調和真實帳務資料。
-- 冪等：重跑第二次會 0 rows。
--
-- 搭配的應用程式碼變更（非 migration）：ConfirmReservation 從此刻起，
-- 對每筆新訂單都即時快照 activities 當下的真實 price_cents/currency。
UPDATE orders o
SET amount_cents = a.price_cents,
    currency     = a.currency
FROM activities a
WHERE o.activity_id = a.id
  AND o.amount_cents IS NULL;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- 警告：這是不分青紅皂白的全面清空，不是只還原本次 Up 動到的列——
-- 沒有欄位能區分「回填值」與「之後由新程式碼寫入的真實快照值」，
-- 刻意不加這種簿記欄位（超出本任務範圍）。僅在剛套用此 migration、
-- 尚未有新訂單透過新程式碼確認之前執行此 Down 才安全；若已有真實訂單，
-- 執行這個 Down 會把它們的真實金額也清空——此時應改為向前修復，而非回滾。
UPDATE orders
SET amount_cents = NULL,
    currency     = NULL;
-- +goose StatementEnd
