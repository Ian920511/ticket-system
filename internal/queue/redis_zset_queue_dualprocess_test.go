package queue

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

// workerEvent is one JSON-line record a dual-process worker subprocess
// prints to stdout for each token it drives through Enqueue/WaitTurn/Leave.
type workerEvent struct {
	Worker        string `json:"worker"`
	Seq           int    `json:"seq"`
	UserID        string `json:"user_id"`
	Token         string `json:"token,omitempty"`
	EnqueueErr    string `json:"enqueue_err,omitempty"`
	WaitErr       string `json:"wait_err,omitempty"`
	EnqueueTSNano int64  `json:"enqueue_ts_ns"`
	AdmitTSNano   int64  `json:"admit_ts_ns,omitempty"`
	LeaveTSNano   int64  `json:"leave_ts_ns,omitempty"`
}

// TestHelperProcess_QueueWorker is not a real test: it is re-exec'd by
// TestRedisZSetQueue_DualProcess_NoStarvation as an independent OS process
// via Go's standard "self re-exec as subprocess worker" idiom (as used by
// the stdlib's own os/exec tests). Under a normal `go test` run (no
// GO_WANT_QUEUE_WORKER env var) it just skips immediately.
func TestHelperProcess_QueueWorker(t *testing.T) {
	if os.Getenv("GO_WANT_QUEUE_WORKER") != "1" {
		t.Skip("not invoked as a queue worker subprocess")
	}

	workerID := os.Getenv("QUEUE_WORKER_ID")
	tokenCount, err := strconv.Atoi(os.Getenv("QUEUE_WORKER_TOKEN_COUNT"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "bad QUEUE_WORKER_TOKEN_COUNT: %v\n", err)
		os.Exit(1)
	}
	window, err := strconv.Atoi(os.Getenv("QUEUE_WORKER_ADMISSION_WINDOW"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "bad QUEUE_WORKER_ADMISSION_WINDOW: %v\n", err)
		os.Exit(1)
	}
	maxSize, err := strconv.Atoi(os.Getenv("QUEUE_WORKER_MAX_SIZE"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "bad QUEUE_WORKER_MAX_SIZE: %v\n", err)
		os.Exit(1)
	}
	leaseMS, err := strconv.Atoi(os.Getenv("QUEUE_WORKER_WAIT_LEASE_TTL_MS"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "bad QUEUE_WORKER_WAIT_LEASE_TTL_MS: %v\n", err)
		os.Exit(1)
	}
	procMS, err := strconv.Atoi(os.Getenv("QUEUE_WORKER_PROC_SLOT_TTL_MS"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "bad QUEUE_WORKER_PROC_SLOT_TTL_MS: %v\n", err)
		os.Exit(1)
	}

	rdb := redis.NewClient(&redis.Options{Addr: os.Getenv("TEST_REDIS_URL"), DB: 1})
	q := NewRedisZSetQueue(rdb, maxSize, window, time.Duration(leaseMS)*time.Millisecond, time.Duration(procMS)*time.Millisecond)

	ctx := context.Background()
	enc := json.NewEncoder(os.Stdout)
	for i := 0; i < tokenCount; i++ {
		userID := fmt.Sprintf("worker-%s-%d", workerID, i)
		ev := workerEvent{Worker: workerID, Seq: i, UserID: userID, EnqueueTSNano: time.Now().UnixNano()}

		token, enqueueErr := q.Enqueue(ctx, userID)
		if enqueueErr != nil {
			ev.EnqueueErr = enqueueErr.Error()
			_ = enc.Encode(ev)
			continue
		}
		ev.Token = string(token)

		waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		waitErr := q.WaitTurn(waitCtx, token)
		cancel()
		if waitErr != nil {
			ev.WaitErr = waitErr.Error()
			_ = enc.Encode(ev)
			continue
		}
		ev.AdmitTSNano = time.Now().UnixNano()

		// Simulated reservation-attempt work, deliberately non-trivial so the
		// hard concurrency cap is actually exercised rather than trivially
		// skipped by everyone finishing before anyone else even polls.
		time.Sleep(30 * time.Millisecond)

		q.Leave(token)
		ev.LeaveTSNano = time.Now().UnixNano()
		_ = enc.Encode(ev)
	}

	q.Close()
	rdb.Close()
	os.Exit(0) // deliberate: skip TestMain's post-m.Run() goleak check for
	// this scripted subprocess, matching the standard Go helper-process idiom.
}

// TestRedisZSetQueue_DualProcess_NoStarvation launches two genuinely
// independent OS processes (not two Queue objects in one Go runtime) sharing
// one real Redis, and verifies the cross-instance starvation bug this
// redesign fixes is structurally gone: neither process's waiting callers are
// ever silently dropped by the other's admission logic, because there is no
// per-process in-memory waiter registry left to miss anyone.
func TestRedisZSetQueue_DualProcess_NoStarvation(t *testing.T) {
	skipIfNoRedis(t)
	flushTestDB(t)

	redisURL := os.Getenv("TEST_REDIS_URL")
	const tokenCount = 12
	const window = 3

	type worker struct {
		stdout, stderr bytes.Buffer
		cmd            *exec.Cmd
	}

	newWorker := func(id string) *worker {
		w := &worker{}
		w.cmd = exec.Command(os.Args[0], "-test.run=^TestHelperProcess_QueueWorker$") //nolint:gosec // G204: re-exec of the test binary itself with a constant flag
		w.cmd.Env = append(os.Environ(),
			"GO_WANT_QUEUE_WORKER=1",
			"TEST_REDIS_URL="+redisURL,
			"QUEUE_WORKER_ID="+id,
			fmt.Sprintf("QUEUE_WORKER_TOKEN_COUNT=%d", tokenCount),
			fmt.Sprintf("QUEUE_WORKER_ADMISSION_WINDOW=%d", window),
			"QUEUE_WORKER_MAX_SIZE=100",
			"QUEUE_WORKER_WAIT_LEASE_TTL_MS=6000",
			"QUEUE_WORKER_PROC_SLOT_TTL_MS=10000",
		)
		w.cmd.Stdout = &w.stdout
		w.cmd.Stderr = &w.stderr
		return w
	}

	workerA := newWorker("A")
	workerB := newWorker("B")

	if err := workerA.cmd.Start(); err != nil {
		t.Fatalf("start worker A: %v", err)
	}
	if err := workerB.cmd.Start(); err != nil {
		t.Fatalf("start worker B: %v", err)
	}

	errA := workerA.cmd.Wait()
	errB := workerB.cmd.Wait()
	if errA != nil {
		t.Fatalf("worker A exited with error: %v\nstdout:\n%s\nstderr:\n%s", errA, workerA.stdout.String(), workerA.stderr.String())
	}
	if errB != nil {
		t.Fatalf("worker B exited with error: %v\nstdout:\n%s\nstderr:\n%s", errB, workerB.stdout.String(), workerB.stderr.String())
	}

	eventsA := parseWorkerEvents(t, workerA.stdout.String())
	eventsB := parseWorkerEvents(t, workerB.stdout.String())
	if len(eventsA) != tokenCount || len(eventsB) != tokenCount {
		t.Fatalf("expected %d events from each worker, got A=%d B=%d", tokenCount, len(eventsA), len(eventsB))
	}

	all := make([]workerEvent, 0, len(eventsA)+len(eventsB))
	all = append(all, eventsA...)
	all = append(all, eventsB...)

	// No starvation: this is the direct proof the cross-instance-discard bug
	// (the old dispatcher's "entry == nil" branch dropping a token whose
	// waiter lived in a different process) is structurally gone.
	for _, ev := range all {
		if ev.EnqueueErr != "" {
			t.Errorf("worker %s seq %d: unexpected enqueue error: %s", ev.Worker, ev.Seq, ev.EnqueueErr)
		}
		if ev.WaitErr != "" {
			t.Errorf("worker %s seq %d: unexpected wait error (starved): %s", ev.Worker, ev.Seq, ev.WaitErr)
		}
	}

	// Intra-worker strict FIFO: within each worker's own seq sequence,
	// admission time must be non-decreasing -- this follows directly from
	// the global INCR-based seq ordering. Deliberately NOT asserted across
	// workers: with window > 1, minor cross-process reordering near the same
	// rank is an accepted, intentional trade-off (see Decision 26).
	assertNonDecreasingAdmission(t, eventsA)
	assertNonDecreasingAdmission(t, eventsB)

	// Hard concurrency cap: sweep-line over all (admit, leave) intervals
	// combined across both processes -- the cap is enforced by shared Redis
	// state, not per-process, so it must hold globally.
	assertMaxConcurrency(t, all, window)
}

func parseWorkerEvents(t *testing.T, output string) []workerEvent {
	t.Helper()
	var events []workerEvent
	scanner := bufio.NewScanner(bytes.NewBufferString(output))
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			continue
		}
		var ev workerEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("unparseable worker output line %q: %v\nfull output:\n%s", line, err, output)
		}
		events = append(events, ev)
	}
	return events
}

// assertNonDecreasingAdmission checks strict intra-worker ordering. Events
// that never completed (LeaveTSNano == 0) are skipped -- their root cause is
// already reported by the per-event error checks in the caller.
func assertNonDecreasingAdmission(t *testing.T, events []workerEvent) {
	t.Helper()
	var prevAdmit int64
	prevSeq := -1
	for _, ev := range events {
		if ev.LeaveTSNano == 0 {
			continue
		}
		if prevSeq >= 0 && ev.AdmitTSNano < prevAdmit {
			t.Errorf("worker %s: admission order violated between seq %d and %d", ev.Worker, prevSeq, ev.Seq)
		}
		prevAdmit = ev.AdmitTSNano
		prevSeq = ev.Seq
	}
}

// assertMaxConcurrency sweep-lines every completed event's (admit, leave)
// interval and asserts the maximum overlap across all of them never exceeds
// window. Checking overlap counts at each interval's start time is
// sufficient to find the true peak, since the maximum overlap must occur
// immediately after some interval begins.
func assertMaxConcurrency(t *testing.T, events []workerEvent, window int) {
	t.Helper()
	completed := make([]workerEvent, 0, len(events))
	for _, ev := range events {
		if ev.LeaveTSNano != 0 {
			completed = append(completed, ev)
		}
	}
	for i, a := range completed {
		open := 0
		for _, b := range completed {
			if b.AdmitTSNano <= a.AdmitTSNano && b.LeaveTSNano > a.AdmitTSNano {
				open++
			}
		}
		if open > window {
			t.Errorf("event %d (worker %s seq %d): observed %d concurrently admitted, want <= %d",
				i, a.Worker, a.Seq, open, window)
		}
	}
}
