package notify

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"
)

const (
	queueCap       = 64
	attemptTimeout = 10 * time.Second
	recordTimeout  = 5 * time.Second
	maxRetryWait   = 15 * time.Minute
)

// retryDelays are the waits between the attempts of one delivery.
var retryDelays = []time.Duration{10 * time.Second, time.Minute, 5 * time.Minute}

// job is one event for one channel.
type job struct {
	ev     Event
	key    string        // incident key; "" for events outside an incident
	cancel chan struct{} // closed when the message is no longer wanted
	// recovered is set before cancel is closed when the problem ended by
	// itself, rather than being muted, stopped or removed.
	recovered bool
}

func (j *job) cancelled() bool {
	select {
	case <-j.cancel:
		return true
	default:
		return false
	}
}

// announces reports whether the job tells about a problem that is on.
func (j *job) announces(key string) bool {
	return j.key == key && (j.ev.Type == EventOpen || j.ev.Type == EventFlapping)
}

type worker struct {
	id      int64
	queue   []*job
	current *job
	dropped int
	wake    chan struct{}
	stop    context.CancelFunc
}

// dispatcher runs one worker with a bounded queue per channel, so a slow
// channel delays only itself.
type dispatcher struct {
	after func(time.Duration) <-chan time.Time
	// send makes one attempt; done records the final outcome.
	send func(ctx context.Context, channel int64, ev Event) error
	done func(ctx context.Context, channel int64, j *job, err error)

	mu      sync.Mutex
	ctx     context.Context
	workers map[int64]*worker
	wg      sync.WaitGroup
}

func (d *dispatcher) enqueue(channel int64, j *job) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.ctx == nil || d.ctx.Err() != nil {
		return
	}
	j.cancel = make(chan struct{})
	w := d.workers[channel]
	if w == nil {
		ctx, stop := context.WithCancel(d.ctx)
		w = &worker{id: channel, wake: make(chan struct{}, 1), stop: stop}
		d.workers[channel] = w
		d.wg.Add(1)
		go d.run(ctx, w)
	}
	if len(w.queue) >= queueCap {
		drop := max(slices.IndexFunc(w.queue, func(q *job) bool { return q.ev.Type == EventRecovered }), 0)
		w.queue = slices.Delete(w.queue, drop, drop+1)
		w.dropped++
	}
	w.queue = append(w.queue, j)
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (d *dispatcher) run(ctx context.Context, w *worker) {
	defer d.wg.Done()
	for ctx.Err() == nil {
		d.mu.Lock()
		var j *job
		if len(w.queue) > 0 {
			j, w.queue = w.queue[0], w.queue[1:]
			w.current = j
		}
		d.mu.Unlock()
		if j == nil {
			select {
			case <-w.wake:
			case <-ctx.Done():
			}
			continue
		}
		d.deliver(ctx, w.id, j)
		d.mu.Lock()
		w.current = nil
		d.mu.Unlock()
	}
}

func (d *dispatcher) deliver(ctx context.Context, channel int64, j *job) {
	for attempt := 0; ; attempt++ {
		if j.cancelled() {
			return
		}
		attemptCtx, cancel := context.WithTimeout(ctx, attemptTimeout)
		err := d.send(attemptCtx, channel, j.ev)
		cancel()
		if err == nil {
			// Accepted, so it must be recorded even while shutting down, or
			// the next start would send it again.
			doneCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
			d.done(doneCtx, channel, j, nil)
			cancel()
			return
		}
		if ctx.Err() != nil || errors.Is(err, ErrNotFound) {
			return // shutting down, or the channel is gone
		}
		var de *DeliveryError
		if (errors.As(err, &de) && de.Permanent) || attempt >= len(retryDelays) {
			d.done(ctx, channel, j, err)
			return
		}
		wait := retryDelays[attempt]
		if de != nil && de.RetryAfter > 0 {
			wait = min(de.RetryAfter, maxRetryWait)
		}
		select {
		case <-d.after(wait):
		case <-j.cancel:
			return
		case <-ctx.Done():
			return
		}
	}
}

// purge drops the not yet delivered announcements of a problem that ended.
// recovered says it ended by itself: a message that still gets through is then
// followed by a recovery.
func (d *dispatcher) purge(key string, recovered bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, w := range d.workers {
		w.queue = slices.DeleteFunc(w.queue, func(j *job) bool { return j.announces(key) })
		if j := w.current; j != nil && j.announces(key) && !j.cancelled() {
			j.recovered = recovered
			close(j.cancel)
		}
	}
}

// pending reports whether an announcement of key is queued or being sent.
func (d *dispatcher) pending(key string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, w := range d.workers {
		if j := w.current; j != nil && j.announces(key) && !j.cancelled() {
			return true
		}
		if slices.ContainsFunc(w.queue, func(j *job) bool { return j.announces(key) }) {
			return true
		}
	}
	return false
}

// keep stops the workers of channels not in ids, discarding their queues.
func (d *dispatcher) keep(ids map[int64]bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for id, w := range d.workers {
		if !ids[id] {
			w.stop()
			delete(d.workers, id)
		}
	}
}

func (d *dispatcher) stopAll() {
	d.keep(nil)
	d.wg.Wait()
}

func (d *dispatcher) stats(channel int64) (queued, dropped int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if w := d.workers[channel]; w != nil {
		return len(w.queue), w.dropped
	}
	return 0, 0
}

func (d *dispatcher) busy() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, w := range d.workers {
		if w.current != nil || len(w.queue) > 0 {
			return true
		}
	}
	return false
}

func (d *dispatcher) queuedMessages(channel int64) []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []string
	if w := d.workers[channel]; w != nil {
		for _, j := range w.queue {
			out = append(out, j.ev.Message)
		}
	}
	return out
}
