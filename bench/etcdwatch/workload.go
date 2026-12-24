package etcdwatch

import (
	"context"
	"fmt"
	"time"

	"github.com/antithesishq/antithesis-sdk-go/assert"
	clientv3 "go.etcd.io/etcd/client/v3"
	"google.golang.org/grpc/metadata"

	"github.com/lawRathod/GoDES/seed"
)

const (
	propertyResumable    = "resumable: watch event revision is at least the requested start revision"
	propertyProgressMin  = "bookmarkable: progress notification revision is at least the requested start revision minus one"
	propertyProgressMono = "bookmarkable: progress notification revisions never decrease"
	propertyProgressLag  = "bookmarkable: progress notification revision is at least the last event revision"
	propertyEventAfter   = "bookmarkable: no event revision is at or below an already received progress revision"
	propertyOrdered      = "ordered: watch event revisions never decrease"
	propertyUnique       = "unique: no (revision, key) repeats within a watch"
	propertyDifferentMem = "sometimes: a watch response came from a different member than the previous response"
	propertyResumed      = "reachable: a watch resumed or reopened"
)

type watchKey struct {
	rev int64
	key string
}

type watchState struct {
	watcher         int
	session         int
	startRev        int64
	reopened        bool
	sawResponse     bool
	lastMemberID    uint64
	lastEventRev    int64
	lastProgressRev int64
	seen            map[watchKey]struct{}
}

// runWatcher mirrors etcd robustness's watch loop: get the current revision,
// open a watch on a future revision (current + 50..100), request progress while
// it lasts, then reopen with a fresh future revision when the short watch
// context expires.
func (s *System) runWatcher(root context.Context, idx int, cli *clientv3.Client) {
	rng := seed.NewSubstreamRNG(uint64(s.seed), fmt.Sprintf("etcdwatch.watch.%d", idx))
	for session := 0; root.Err() == nil; session++ {
		getCtx, getCancel := context.WithTimeout(root, 200*time.Millisecond)
		resp, err := cli.Get(getCtx, Prefix)
		getCancel()
		if err != nil {
			s.watchGetErrs.Add(1)
			select {
			case <-root.Done():
				return
			case <-time.After(20 * time.Millisecond):
			}
			continue
		}
		offset := 50 + rng.Int64N(51) // 50..100 inclusive, as etcd Range.Rand
		startRev := resp.Header.Revision + offset

		// A unique metadata key gives each watch session its own client watch
		// stream and server stream, so the server's progress ticker starts with
		// the watch instead of at an arbitrary phase of an older stream.
		metaCtx := metadata.NewOutgoingContext(root, metadata.Pairs("watch-session", fmt.Sprintf("%d-%d", idx, session)))
		sessionCtx, cancelSession := context.WithTimeout(metaCtx, time.Duration(s.cfg.SessionMs)*time.Millisecond)
		ch := cli.Watch(
			sessionCtx, Prefix,
			clientv3.WithRev(startRev),
			clientv3.WithPrefix(),
			clientv3.WithProgressNotify(),
			clientv3.WithPrevKV(),
		)
		s.watchSessions.Add(1)
		st := &watchState{
			watcher:  idx,
			session:  session,
			startRev: startRev,
			reopened: session > 0,
			seen:     map[watchKey]struct{}{},
		}

		requestEvery := time.Duration(s.cfg.RequestProgressMs)*time.Millisecond + time.Duration(idx*3)*time.Millisecond
		progress := time.NewTicker(requestEvery)
		responses := 0
	sessionLoop:
		for {
			select {
			case <-root.Done():
				break sessionLoop
			case <-sessionCtx.Done():
				break sessionLoop
			case <-progress.C:
				pctx, pcancel := context.WithTimeout(sessionCtx, 80*time.Millisecond)
				_ = cli.RequestProgress(pctx)
				pcancel()
			case resp, ok := <-ch:
				if !ok {
					break sessionLoop
				}
				responses++
				st.handle(s, &resp)
				if resp.Canceled {
					s.watchCanceled.Add(1)
					break sessionLoop
				}
			}
		}
		progress.Stop()
		cancelSession()
		if root.Err() != nil {
			return
		}
		if responses == 0 {
			select {
			case <-root.Done():
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	}
}

func (st *watchState) details(s *System, resp *clientv3.WatchResponse) map[string]any {
	return map[string]any{
		"member_id":         resp.Header.MemberId,
		"member":            s.memberName(resp.Header.MemberId),
		"watch":             st.watcher,
		"session":           st.session,
		"start_revision":    st.startRev,
		"response_revision": resp.Header.Revision,
	}
}

func cloneDetails(in map[string]any) map[string]any {
	out := make(map[string]any, len(in)+4)
	for k, v := range in {
		out[k] = v
	}
	return out
}

func (st *watchState) handle(s *System, resp *clientv3.WatchResponse) {
	d := st.details(s, resp)
	if st.lastMemberID != 0 {
		prev := st.lastMemberID
		changed := resp.Header.MemberId != prev
		cd := cloneDetails(d)
		cd["previous_member_id"] = prev
		cd["previous_member"] = s.memberName(prev)
		assert.Sometimes(changed, propertyDifferentMem, cd)
		if changed {
			s.memberChanges.Add(1)
		}
	}
	st.lastMemberID = resp.Header.MemberId
	if st.reopened && !st.sawResponse {
		assert.Reachable(propertyResumed, cloneDetails(d))
	}
	st.sawResponse = true

	if resp.Canceled {
		s.watchErrors.Add(1)
		return
	}

	if resp.IsProgressNotify() {
		rev := resp.Header.Revision
		s.progressNotes.Add(1)
		pd := cloneDetails(d)
		pd["progress_revision"] = rev
		// A watch from startRev has delivered every event up to startRev-1 before it starts, so a
		// progress notice at startRev-1 claims nothing false. Below that it is the #20221 symptom.
		assert.Always(rev >= st.startRev-1, propertyProgressMin, pd)
		if st.lastProgressRev > 0 {
			md := cloneDetails(pd)
			md["last_progress_revision"] = st.lastProgressRev
			assert.Always(rev >= st.lastProgressRev, propertyProgressMono, md)
		}
		if st.lastEventRev > 0 {
			ld := cloneDetails(pd)
			ld["last_event_revision"] = st.lastEventRev
			assert.Always(rev >= st.lastEventRev, propertyProgressLag, ld)
		}
		if rev > st.lastProgressRev {
			st.lastProgressRev = rev
		}
		return
	}

	for _, ev := range resp.Events {
		if ev.Kv == nil {
			continue
		}
		rev := ev.Kv.ModRevision
		key := string(ev.Kv.Key)
		s.watchEvents.Add(1)
		ed := cloneDetails(d)
		ed["event_revision"] = rev
		ed["key"] = key
		ed["event_type"] = ev.Type.String()
		if ev.Kv.Version > 0 {
			ed["mod_revision"] = rev
		}
		assert.Always(rev >= st.startRev, propertyResumable, ed)
		if st.lastEventRev > 0 {
			od := cloneDetails(ed)
			od["last_event_revision"] = st.lastEventRev
			assert.Always(rev >= st.lastEventRev, propertyOrdered, od)
		}
		if st.lastProgressRev > 0 {
			bd := cloneDetails(ed)
			bd["last_progress_revision"] = st.lastProgressRev
			assert.Always(rev > st.lastProgressRev, propertyEventAfter, bd)
		}
		k := watchKey{rev: rev, key: key}
		_, dup := st.seen[k]
		assert.Always(!dup, propertyUnique, cloneDetails(ed))
		if !dup {
			st.seen[k] = struct{}{}
		}
		if rev > st.lastEventRev {
			st.lastEventRev = rev
		}
	}
}

// startPutPacer feeds up to PutBurst immediate tokens and then PutQPS tokens
// per virtual second. The token channel is a bounded burst: when all writers
// are stalled behind a blackholed follower, tokens are dropped rather than
// queued without bound.
func (s *System) startPutPacer(ctx context.Context) <-chan struct{} {
	burst := s.cfg.PutBurst
	tokens := make(chan struct{}, max(burst, 1))
	for i := 0; i < burst; i++ {
		tokens <- struct{}{}
	}
	go func() {
		defer close(tokens)
		interval := time.Second / time.Duration(s.cfg.PutQPS)
		if interval < time.Millisecond {
			interval = time.Millisecond
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				select {
				case tokens <- struct{}{}:
				default:
				}
			}
		}
	}()
	return tokens
}

func (s *System) runWriter(root context.Context, idx int, cli *clientv3.Client) {
	// The pacer channel is installed on the System by Drive through a package
	// context field; each writer reads the same channel.
	tokens := s.putTokens
	rng := seed.NewSubstreamRNG(uint64(s.seed), fmt.Sprintf("etcdwatch.writer.%d", idx))
	seq := 0
	for {
		select {
		case <-root.Done():
			return
		case _, ok := <-tokens:
			if !ok {
				return
			}
		}
		pod := rng.Int64N(int64(s.cfg.Pods))
		key := fmt.Sprintf("%sdefault/pod-%02d", Prefix, pod)
		value := fmt.Sprintf("%d-%d", idx, seq)
		seq++
		ctx, cancel := context.WithTimeout(root, 200*time.Millisecond)
		_, err := cli.Put(ctx, key, value)
		cancel()
		s.putsAttempted.Add(1)
		if err != nil {
			s.putsFailed.Add(1)
		} else {
			s.putsOK.Add(1)
		}
	}
}
