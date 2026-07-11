# Single source of truth for test/lint/migration commands (local + CI).

# Test DB is the tmpfs container on 5433 — never 5432 locally (CLAUDE.md rule).
TEST_DATABASE_URL ?= postgres://ticket:ticket@localhost:5433/ticketdb_test?sslmode=disable
# Real-Redis queue integration cases are opt-in: leave empty to skip them.
TEST_REDIS_URL ?=
# Extra go test flags injected by CI (e.g. -coverprofile=...).
GOTEST_FLAGS ?=

.PHONY: test test-integration test-e2e test-all lint migrate-test db-certs

# Unit tests: no external services; DB/Redis-gated tests self-skip.
# Env vars are force-cleared so the result is deterministic regardless of shell env.
test:
	TEST_DATABASE_URL= TEST_REDIS_URL= go test -race $(GOTEST_FLAGS) ./...

# Packages that talk to Postgres/Redis (needs postgres-test on 5433 up).
test-integration:
	TEST_DATABASE_URL="$(TEST_DATABASE_URL)" TEST_REDIS_URL="$(TEST_REDIS_URL)" go test -race -p 1 -timeout 120s $(GOTEST_FLAGS) ./internal/repository/... ./internal/queue/... ./internal/service/...

test-e2e:
	TEST_DATABASE_URL="$(TEST_DATABASE_URL)" go test -race -p 1 -timeout 120s $(GOTEST_FLAGS) ./e2e/...

# Everything (the CLAUDE.md canonical command). -p 1: serialize packages sharing the test DB.
# -count=1: bypass the go test cache — cached "ok" replays old results without
# touching the DB at all, which defeats the point of a full verification run.
test-all:
	TEST_DATABASE_URL="$(TEST_DATABASE_URL)" TEST_REDIS_URL="$(TEST_REDIS_URL)" go test -race -p 1 -count=1 $(GOTEST_FLAGS) ./...

lint:
	golangci-lint run

migrate-test:
	goose -dir migrations postgres "$(TEST_DATABASE_URL)" up

# --- TLS (R-23): self-signed cert for the compose `postgres` service ---
PG_CERT_DIR ?= certs/postgres

# Idempotent (skips if server.crt/server.key exist; FORCE=1 to regenerate).
# Runs inside a throwaway container, not host openssl+chown — see
# scripts/gen-dev-certs.sh for why.
db-certs:
	PG_CERT_DIR="$(PG_CERT_DIR)" FORCE="$(FORCE)" ./scripts/gen-dev-certs.sh

# --- Kubernetes (R-20): local kind cluster deploy/verify workflow ---
KIND_CLUSTER_NAME ?= ticket-system
K8S_NAMESPACE     ?= ticket-system
# Overlay to build/apply. overlays/prod is aspirational (no git remote is
# configured in this repo, so no image has ever been pushed to ghcr.io).
K8S_OVERLAY       ?= deploy/k8s/overlays/dev
IMAGE_TAG         ?= ticket-system:local
MIGRATE_TIMEOUT   ?= 120s
ROLLOUT_TIMEOUT   ?= 120s
# Pin a real tag; re-check the latest at
# https://github.com/cert-manager/cert-manager/releases before bumping.
CERT_MANAGER_VERSION ?= v1.21.0

.PHONY: k8s-dev-deps-up k8s-dev-deps-down k8s-cluster-up k8s-cluster-down k8s-image-load k8s-secrets-check k8s-cert-manager-install k8s-cert-issuer-apply k8s-cert-check k8s-migrate k8s-migrate-logs k8s-deploy k8s-rollout-status k8s-kill-pod k8s-smoke k8s-dev-up k8s-dev-down

# Postgres/Redis for the dev/kind overlay to reach via host.docker.internal.
# `stop` (not `down`): leaves volumes and any other running compose services alone.
k8s-dev-deps-up:
	docker compose up -d postgres redis

k8s-dev-deps-down:
	docker compose stop postgres redis

k8s-cluster-up:
	kind create cluster --name $(KIND_CLUSTER_NAME)

k8s-cluster-down:
	kind delete cluster --name $(KIND_CLUSTER_NAME)

# cert-manager (R-23): official static release manifest, not Helm — this
# repo's k8s workflow is pure kubectl+kustomize. Installs CRDs + controller +
# webhook + cainjector into their own `cert-manager` namespace. The wait
# matters: the webhook must actually be serving before k8s-cert-issuer-apply
# (or anything else referencing a ClusterIssuer/Certificate) is applied,
# since both are validated by it.
k8s-cert-manager-install:
	kubectl apply -f https://github.com/cert-manager/cert-manager/releases/download/$(CERT_MANAGER_VERSION)/cert-manager.yaml
	kubectl wait --for=condition=Available deployment --all -n cert-manager --timeout=120s

# ClusterIssuer is cluster-scoped: applied as its own standalone
# kustomization with no `namespace:` field anywhere in it (see
# overlays/{dev,prod}/cert-issuer/) — never folded into k8s-deploy's build,
# which sets `namespace:` and would incorrectly stamp one onto it.
k8s-cert-issuer-apply:
	kubectl apply -k $(K8S_OVERLAY)/cert-issuer

# Acceptance-verification helper: confirms cert-manager's ingress-shim
# actually issued a working certificate for the Ingress (run after
# k8s-deploy — the Ingress's annotation is what triggers issuance).
k8s-cert-check:
	kubectl wait --for=condition=Ready certificate/ticket-api-tls -n $(K8S_NAMESPACE) --timeout=60s
	kubectl get secret ticket-api-tls -n $(K8S_NAMESPACE) -o jsonpath='{.data.tls\.crt}' | base64 -d | openssl x509 -noout -subject -issuer -dates

# Build+load combined: there's no scenario in this workflow where you'd want one without the other.
k8s-image-load:
	docker build -t $(IMAGE_TAG) .
	kind load docker-image $(IMAGE_TAG) --name $(KIND_CLUSTER_NAME)

# Guards against kustomize's own cryptic failure if secrets.env is missing.
k8s-secrets-check:
	@test -f $(K8S_OVERLAY)/secret/secrets.env || (echo "Missing $(K8S_OVERLAY)/secret/secrets.env — copy secret/secrets.env.example and fill in real values" && exit 1)

# Delete-then-apply-then-wait: Job.spec.template is immutable, so a changed
# pod spec must be recreated, not patched. Must complete before k8s-deploy.
k8s-migrate:
	kubectl delete job/ticket-migrate -n $(K8S_NAMESPACE) --ignore-not-found
	kubectl apply -k $(K8S_OVERLAY)/migrate
	kubectl wait --for=condition=complete job/ticket-migrate -n $(K8S_NAMESPACE) --timeout=$(MIGRATE_TIMEOUT)

k8s-migrate-logs:
	kubectl logs job/ticket-migrate -n $(K8S_NAMESPACE) --all-containers

# Main overlay only — run this after k8s-migrate, never before.
k8s-deploy:
	kubectl apply -k $(K8S_OVERLAY)
	kubectl rollout status deployment/ticket-api -n $(K8S_NAMESPACE) --timeout=$(ROLLOUT_TIMEOUT)

k8s-rollout-status:
	kubectl rollout status deployment/ticket-api -n $(K8S_NAMESPACE)

# Acceptance-test helper: deletes one of the 2 running api pods.
k8s-kill-pod:
	kubectl delete pod -n $(K8S_NAMESPACE) $$(kubectl get pods -n $(K8S_NAMESPACE) -l app.kubernetes.io/component=api -o jsonpath='{.items[0].metadata.name}')

# Native k6 (not containerized): avoids Docker Desktop's limited --network
# host support, since kubectl port-forward binds straight to host localhost.
k8s-smoke:
	kubectl port-forward -n $(K8S_NAMESPACE) svc/ticket-api 18080:8080 & \
	PF_PID=$$!; \
	trap 'kill $$PF_PID 2>/dev/null' EXIT; \
	sleep 2; \
	BASE_URL=http://localhost:18080 k6 run loadtest/smoke.js

k8s-dev-up:
	$(MAKE) k8s-dev-deps-up
	$(MAKE) k8s-cluster-up
	$(MAKE) k8s-cert-manager-install
	$(MAKE) k8s-cert-issuer-apply
	$(MAKE) k8s-image-load
	$(MAKE) k8s-secrets-check
	$(MAKE) k8s-migrate
	$(MAKE) k8s-deploy
	$(MAKE) k8s-cert-check

# Deliberately does not also stop Postgres/Redis — you may still want those for other local work.
k8s-dev-down:
	$(MAKE) k8s-cluster-down

# --- Backup & Restore (R-22): nightly pg_dump + rank-based retention + restore drill ---
# Local dump output directory; retention counts (7 daily + 4 weekly) are the
# roadmap's exact spec, not a per-environment knob, so they're hardcoded
# constants inside scripts/backup.sh rather than Makefile/.env vars.
BACKUP_DIR ?= backups

.PHONY: backup restore-drill

# Dumps the *dev* postgres service (5432, persistent pgdata volume). Read-only
# against its source (pg_dump never mutates), safe to run anytime.
backup:
	BACKUP_DIR="$(BACKUP_DIR)" ./scripts/backup.sh

# Restores the latest dump into postgres-test (5433, disposable tmpfs) and
# runs goose version check + SQL smoke tests. Never targets 5432 — hard-coded
# in scripts/restore-drill.sh, not configurable via this target.
restore-drill:
	BACKUP_DIR="$(BACKUP_DIR)" TEST_DATABASE_URL="$(TEST_DATABASE_URL)" ./scripts/restore-drill.sh
