-- +goose Up
-- +goose StatementBegin
-- 每個既有活動建一個「General Admission」預設票種，價格/幣別從該活動當下
-- 的 price_cents/currency 複製——這是真回填不是佔位符，因為在票種存在之前
-- 每個活動本來就只有這一種（唯一一種）票。冪等：重跑第二次是 0 rows。
INSERT INTO ticket_tiers (activity_id, name, price_cents, currency)
SELECT a.id, 'General Admission', a.price_cents, a.currency
FROM activities a
WHERE NOT EXISTS (SELECT 1 FROM ticket_tiers tt WHERE tt.activity_id = a.id);
-- +goose StatementEnd
-- +goose StatementBegin
UPDATE ticket_stock ts
SET tier_id = tt.id
FROM ticket_tiers tt
WHERE tt.activity_id = ts.activity_id AND ts.tier_id IS NULL;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- 警告：這是不分青紅皂白的全面清空，不是只還原本次 Up 動到的列——只在剛套用
-- 此 migration、尚未有真實票種流量時執行才安全（比照 20260706194302 的 Down）。
UPDATE ticket_stock SET tier_id = NULL;
-- +goose StatementEnd
-- +goose StatementBegin
DELETE FROM ticket_tiers;
-- +goose StatementEnd
