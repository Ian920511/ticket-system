-- +goose Up

-- GetActiveReservations: covers user_id filter + ORDER BY created_at DESC
-- (expires_at > now() becomes a cheap residual filter on the already-small active set)
CREATE INDEX idx_reservations_user_active_created
  ON reservations(user_id, created_at DESC)
  WHERE status = 'active';

-- GetUserOrders: covers user_id filter + ORDER BY created_at DESC (eliminates sort)
CREATE INDEX idx_orders_user_created
  ON orders(user_id, created_at DESC);

-- +goose Down
DROP INDEX IF EXISTS idx_reservations_user_active_created;
DROP INDEX IF EXISTS idx_orders_user_created;
