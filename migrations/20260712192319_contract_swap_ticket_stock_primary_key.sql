-- +goose Up
-- +goose StatementBegin
-- 全 repo 第一個修改既有表格 PRIMARY KEY 的 migration。兩句在同一個
-- transaction（goose 預設）內一起 commit，外部任何連線都不會看到
-- ticket_stock 一度沒有主鍵的狀態。
--
-- 鎖行為：兩句都需要 ACCESS EXCLUSIVE——最強的鎖，會跟任何併發讀寫衝突，
-- 包括 CreateReservation/ConfirmReservation/CancelReservation 正在跑的
-- 一般 row UPDATE。但因為 ticket_stock 列數不多（活動數 × 票種數），鎖住
-- 之後實際要做的工作很快：DROP CONSTRAINT 只動 catalog；
-- ADD CONSTRAINT ... PRIMARY KEY USING INDEX 是直接掛上前一個 migration
-- 已經蓋好的索引，不是在鎖裡面重新建索引或排序。
--
-- 真正的風險不是「做的事」，是「搶到鎖」本身：如果套用當下有任何其他
-- session 對 ticket_stock 持有哪怕是很弱的鎖（一個卡住的連線、一條手動下
-- 的長查詢），這句就會排隊等待——一旦排隊，Postgres 的 FIFO 鎖佇列會讓
-- 「新進來的」reservation UPDATE 全部排在這個 migration 後面（DDL lock
-- convoy）。務必挑低流量時段執行，執行前用 pg_stat_activity/pg_locks
-- 確認沒有東西正持有 ticket_stock 的鎖——不要因為表小就假設這步自動安全。
ALTER TABLE ticket_stock DROP CONSTRAINT IF EXISTS ticket_stock_pkey;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE ticket_stock
    ADD CONSTRAINT ticket_stock_pkey PRIMARY KEY USING INDEX ticket_stock_pkey_new;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- 只有在回滾當下每個活動都還恰好只有一個票種時才安全——一旦任何活動有
-- 第二個票種，還原成單欄 UNIQUE(activity_id) 會直接違反唯一性。
--
-- 注意：ADD CONSTRAINT ... USING INDEX 會把 ticket_stock_pkey_new 這個
-- 索引改名成 ticket_stock_pkey（Postgres 的內建行為，索引跟著約束走）。
-- 這裡 DROP CONSTRAINT 會把約束跟它背後的索引一起砍掉，所以回滾完成後
-- ticket_stock_pkey_new 這個名字已經不存在於任何形式——上一個 migration
-- （20260712192318）自己的 Down 用 IF EXISTS 處理這個情況，屆時會是
-- 無害的 no-op，不是遺漏。
ALTER TABLE ticket_stock DROP CONSTRAINT IF EXISTS ticket_stock_pkey;
-- +goose StatementEnd
-- +goose StatementBegin
ALTER TABLE ticket_stock ADD PRIMARY KEY (activity_id);
-- +goose StatementEnd
