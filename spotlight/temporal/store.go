package temporal

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	commonpb "go.temporal.io/api/common/v1"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/server/common/persistence/serialization"
)

// StoreCounts is the durable store's own account of what the run left in it, read straight out of the database the server wrote.
type StoreCounts struct {
	// MatchingTasks and MatchingTasksV2 are the durable matching buffers: rows a task reader will
	// read.
	MatchingTasks   int64
	MatchingTasksV2 int64
	// TaskQueues and TaskQueuesV2 count the queue metadata rows, one series per task-queue name and
	// partition. They are not a leak by themselves -- a queue's metadata outlives its tasks.
	TaskQueues   int64
	TaskQueuesV2 int64
	// CurrentExecutions counts the executions the store still holds as open. It is the durable twin
	// of no_execution_left_open, which reads the same fact through the API.
	CurrentExecutions int64
	ResidualRows      int64
	BelowAck          int64
	AboveAck          int64
	OrphanRows        int64
	LiveRows          int64
	// Ranges is how many distinct range_hashes the residual rows carry.
	Ranges int64

	Expired int64
	Queues  []QueueCounts
	// ResidualSample names a few of those rows -- workflow id and Temporal task type -- so a reader
	// sees the evidence rather than only its count.
	ResidualSample []string
	// Decoded is how many rows the decoder understood, and DecodeErr the first failure. A row the
	// bench cannot decode is not counted as residual: unknown is not guilty.
	Decoded   int64
	DecodeErr string
	// Err is why the store could not be read, when it could not. A read that failed is reported,
	// never silently omitted.
	Err string
}

const errNoStoreYet = "!nosuchdsn"

func storeDSN(seed int64, onDisk bool, tag string) (storeSpec, error) {
	if !onDisk {
		name := fmt.Sprintf("godes-tn-%d-%s", seed, tag)
		attrs := map[string]string{"mode": "memory", "cache": "shared"}
		return storeSpec{
			name:  name,
			attrs: attrs,
			open:  fmt.Sprintf("file:%s?mode=memory&cache=shared", name),
		}, nil
	}
	dir := filepath.Join(os.TempDir(), fmt.Sprintf("godes-tn-%d-%s", seed, tag))
	if err := os.RemoveAll(dir); err != nil {
		return storeSpec{}, fmt.Errorf("clear store directory %s: %w", dir, err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return storeSpec{}, fmt.Errorf("create store directory %s: %w", dir, err)
	}
	file := filepath.Join(dir, "store.db")
	return storeSpec{name: file, open: file}, nil
}

type storeSpec struct {
	name  string
	attrs map[string]string
	open  string
}

// storeReadTimeout bounds one store read.
const storeReadTimeout = 10 * time.Second

// readStore reads the store under a deadline; see storeReadTimeout.
func (s *System) readStore() StoreCounts {
	ctx, cancel := context.WithTimeout(context.Background(), storeReadTimeout)
	defer cancel()
	return s.readStoreBlocking(ctx)
}

func (s *System) readStoreBlocking(ctx context.Context) StoreCounts {
	var out StoreCounts
	db, err := sql.Open("sqlite", s.dsn.open)
	if err != nil {
		out.Err = err.Error()
		return out
	}
	defer func() { _ = db.Close() }()

	count := func(table string) int64 {
		var n int64
		if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&n); err != nil {
			out.Err = table + ": " + err.Error()
			return 0
		}
		return n
	}
	out.MatchingTasks = count("tasks")
	out.MatchingTasksV2 = count("tasks_v2")
	out.TaskQueues = count("task_queues")
	out.TaskQueuesV2 = count("task_queues_v2")
	out.CurrentExecutions = count("current_executions")

	s.residualTasks(ctx, db, &out)
	return out
}

// residualTasks decodes the durable matching buffer and counts the rows whose execution this run
// already finished.
func (s *System) residualTasks(ctx context.Context, db *sql.DB, out *StoreCounts) {
	acks := s.queueInfos(ctx, db)
	ranges := s.rangeKeys(ctx, db)
	rows, err := db.QueryContext(ctx, "SELECT range_hash, task_queue_id, task_id, data, data_encoding FROM tasks")
	if err != nil {
		out.Err = "tasks: " + err.Error()
		return
	}
	defer func() { _ = rows.Close() }()

	ser := serialization.NewSerializer()
	for rows.Next() {
		var queueID, data []byte
		var taskID, rangeHash int64
		var encoding string
		if err := rows.Scan(&rangeHash, &queueID, &taskID, &data, &encoding); err != nil {
			out.DecodeErr = shortText(err.Error())
			return
		}
		info, err := ser.TaskInfoFromBlob(&commonpb.DataBlob{
			EncodingType: encodingOf(encoding),
			Data:         data,
		})
		if err != nil {
			if out.DecodeErr == "" {
				out.DecodeErr = shortText(err.Error())
			}
			continue
		}
		out.Decoded++
		id := info.GetData().GetWorkflowId()
		if !s.startedByThisRun(id) {
			continue
		}
		if !s.terminalOnServer(id) {
			continue
		}
		out.ResidualRows++
		if expiry := info.GetData().GetExpiryTime(); expiry != nil && expiry.AsTime().Before(time.Now()) {
			out.Expired++
		}
		if _, live := ranges[rangeKey(rangeHash, queueID)]; live {
			out.LiveRows++
		} else {
			out.OrphanRows++
		}
		if q, ok := acks[string(queueID)]; ok && taskID <= q.ack {
			out.BelowAck++
		} else {
			out.AboveAck++
		}
		if q, ok := acks[string(queueID)]; ok {
			q.rows++
			if expiry := info.GetData().GetExpiryTime(); expiry != nil && expiry.AsTime().Before(time.Now()) {
				q.expired++
			}
		}
		if len(out.ResidualSample) < 8 {
			queue := "normal"
			if strings.Contains(string(queueID), "temporal-sticky") {
				queue = "sticky"
			}
			out.ResidualSample = append(out.ResidualSample, id+"("+queue+")")
		}
	}
	sort.Strings(out.ResidualSample)
	for _, q := range acks {
		out.Queues = append(out.Queues, QueueCounts{
			Name:     q.name,
			Kind:     q.kind.String(),
			Type:     q.ttype.String(),
			AckLevel: q.ack,
			Rows:     q.rows,
			Expired:  q.expired,
		})
	}
	sort.Slice(out.Queues, func(i, j int) bool { return out.Queues[i].Rows > out.Queues[j].Rows })
	if err := rows.Err(); err != nil && out.DecodeErr == "" {
		out.DecodeErr = shortText(err.Error())
	}
}

// QueueCounts is one persisted matching queue as the run left it.
type QueueCounts struct {
	// Name is the queue's own name: `temporal` for the world's own queue, `temporal-sticky-...`
	// for a worker's private one, `temporal-sys-...` for the server's.
	Name string
	// Kind and Type are what the queue is for.
	Kind     string
	Type     string
	AckLevel int64
	Rows     int64
	// Expired is how many of those rows are already past expiry, which no reader will dispatch.
	Expired      int64
	SubqueueAcks []int64
}

// queueInfo is one persisted matching queue: what it is, and the ack level it has persisted.
type queueInfo struct {
	name    string
	kind    enumspb.TaskQueueKind
	ttype   enumspb.TaskQueueType
	ack     int64
	rows    int64
	expired int64
	sqAcks  []int64
}

// rangeKey identifies one matching queue ownership range.
type rangeKeyT struct {
	hash  int64
	queue string
}

// rangeKey is the (range_hash, task_queue_id) pair every delete is scoped to.
func rangeKey(hash int64, queueID []byte) rangeKeyT {
	return rangeKeyT{hash: hash, queue: string(queueID)}
}

// rangeKeys reads the (range_hash, task_queue_id) pairs the queue metadata currently holds. A row
// whose pair is absent from this set can never be deleted by a scoped delete.
func (s *System) rangeKeys(ctx context.Context, db *sql.DB) map[rangeKeyT]struct{} {
	out := make(map[rangeKeyT]struct{})
	rows, err := db.QueryContext(ctx, "SELECT range_hash, task_queue_id FROM task_queues")
	if err != nil {
		return out
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var hash int64
		var queueID []byte
		if err := rows.Scan(&hash, &queueID); err != nil {
			return out
		}
		out[rangeKey(hash, queueID)] = struct{}{}
	}
	return out
}

// queueInfos reads every persisted matching queue's metadata, keyed by the queue's own id bytes.
func (s *System) queueInfos(ctx context.Context, db *sql.DB) map[string]*queueInfo {
	out := make(map[string]*queueInfo)
	rows, err := db.QueryContext(ctx, "SELECT task_queue_id, data, data_encoding FROM task_queues")
	if err != nil {
		return out
	}
	defer func() { _ = rows.Close() }()
	ser := serialization.NewSerializer()
	for rows.Next() {
		var queueID, data []byte
		var encoding string
		if err := rows.Scan(&queueID, &data, &encoding); err != nil {
			return out
		}
		info, err := ser.TaskQueueInfoFromBlob(&commonpb.DataBlob{
			EncodingType: encodingOf(encoding),
			Data:         data,
		})
		if err != nil {
			continue
		}
		qi := &queueInfo{
			name:  info.GetName(),
			kind:  info.GetKind(),
			ttype: info.GetTaskType(),
			ack:   info.GetAckLevel(),
		}
		for _, sq := range info.GetSubqueues() {
			qi.sqAcks = append(qi.sqAcks, sq.GetAckLevel())
		}
		out[string(queueID)] = qi
	}
	return out
}

// startedByThisRun reports whether a workflow id belongs to this run's started work.
func (s *System) startedByThisRun(id string) bool {
	_, ok := s.outcomes[id]
	if ok {
		return true
	}
	for _, run := range s.runsSnapshot() {
		if run.GetID() == id {
			return true
		}
	}
	return false
}

// terminalOnServer reports whether the server said this execution was finished.
func (s *System) terminalOnServer(id string) bool {
	st, ok := s.statusByID[id]
	return ok && st != enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING
}

// encodingOf maps the row's encoding column onto the enum the serializer wants.
func encodingOf(v string) enumspb.EncodingType {
	if t, ok := enumspb.EncodingType_value[v]; ok {
		return enumspb.EncodingType(t)
	}
	return enumspb.ENCODING_TYPE_PROTO3
}
