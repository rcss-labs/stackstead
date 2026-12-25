package imageupdate

import (
	"context"
	"fmt"
	"time"

	"github.com/rcss-labs/stackstead/internal/engine"
	"github.com/rcss-labs/stackstead/internal/state"
)

const (
	gatePoll     = 2 * time.Second
	gateProgress = 10 * time.Second
	// startWait bounds the wait for containers to appear and settle before a
	// healthcheck is known.
	startWait = 30 * time.Second
	// settleTime is how long a service without a healthcheck must keep running:
	// a broken image usually starts and then crashes within seconds.
	settleTime = 10 * time.Second
)

// GateResult is the verdict of the health gate.
type GateResult struct {
	OK             bool
	Reason         string
	HasHealthcheck bool
	Waited         time.Duration
}

// gateTimeout is the longest Docker can stay in "starting" before it declares
// a container unhealthy, plus a margin.
func gateTimeout(h *engine.HealthConfig) time.Duration {
	interval, timeout, retries := h.Interval, h.Timeout, h.Retries
	if interval <= 0 {
		interval = 30 * time.Second
	}
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	if retries <= 0 {
		retries = 3
	}
	return h.StartPeriod + time.Duration(retries+1)*(interval+timeout) + 30*time.Second
}

// waitHealthy waits until every container of the service runs imageID and is
// healthy, or keeps running for settleTime when it has no healthcheck. replicas is how many
// containers must be there. A job may also end, with exit code 0.
func (s *Service) waitHealthy(ctx context.Context, project, service, imageID string, replicas int, job bool, out func(string)) GateResult {
	replicas = max(replicas, 1)
	var changes <-chan state.Change
	if s.cfg.Changes != nil {
		ch, cancel := s.cfg.Changes()
		defer cancel()
		changes = ch
	}
	start := s.cfg.Now()
	timeout := startWait
	lastProgress := start
	restarts := map[string]int{}
	var settling time.Time // since when everything runs without a healthcheck
	res := GateResult{}
	done := func(ok bool, reason string) GateResult {
		res.OK, res.Reason, res.Waited = ok, reason, s.cfg.Now().Sub(start)
		return res
	}
	for {
		if ctx.Err() != nil {
			return done(false, "cancelled before the health check finished")
		}
		list, err := s.cfg.Engine.Containers(ctx)
		var inspected []engine.ContainerInspect
		if err == nil {
			for _, c := range serviceContainers(list, project, service) {
				in, ierr := s.cfg.Engine.InspectContainer(ctx, c.ID)
				if ierr != nil {
					err = ierr
					break
				}
				inspected = append(inspected, in)
			}
		}
		status := "starting"
		if err == nil && len(inspected) >= replicas {
			healthy, running, ended := true, true, 0
			for _, c := range inspected {
				if c.ImageID != imageID {
					return done(false, "a container runs a different image than expected")
				}
				res.HasHealthcheck = res.HasHealthcheck || c.Healthcheck != nil
				seen, ok := restarts[c.ID]
				if !ok {
					restarts[c.ID] = c.RestartCount
				}
				switch {
				case job && c.State == "exited" && c.ExitCode == 0:
					ended++
					continue
				case c.State == "exited" || c.State == "dead":
					return done(false, fmt.Sprintf("container exited with code %d", c.ExitCode))
				case c.State == "restarting" || ok && c.RestartCount > seen:
					return done(false, "container is restarting")
				case c.Healthcheck != nil && c.Health == "unhealthy":
					return done(false, "healthcheck reports unhealthy")
				}
				running = running && c.State == "running"
				if c.Healthcheck != nil {
					timeout = max(timeout, gateTimeout(c.Healthcheck))
					healthy = healthy && c.Health == "healthy"
				}
			}
			if ended == len(inspected) {
				out("finished with exit code 0, as before")
				return done(true, "")
			}
			if running && healthy {
				if res.HasHealthcheck {
					out("healthy")
					return done(true, "")
				}
				// Without a healthcheck a restart already counted means a crash loop.
				for _, n := range restarts {
					if n > 0 {
						return done(false, "container is restarting")
					}
				}
				now := s.cfg.Now()
				if settling.IsZero() {
					settling, status = now, "running"
					timeout = max(timeout, now.Sub(start)+settleTime)
				}
				if now.Sub(settling) >= settleTime {
					out(fmt.Sprintf("no healthcheck: only checked that the container kept running for %s", settleTime))
					return done(true, "")
				}
			} else {
				settling = time.Time{}
			}
		}
		now := s.cfg.Now()
		waited := now.Sub(start)
		if waited >= timeout {
			return done(false, fmt.Sprintf("timed out after %s waiting for the service to become healthy", timeout))
		}
		if now.Sub(lastProgress) >= gateProgress {
			lastProgress = now
			out(fmt.Sprintf("waiting for healthy (%s, %s / %s)", status, waited.Round(time.Second), timeout.Round(time.Second)))
		}
		s.pause(ctx, project, changes, min(gatePoll, timeout-waited))
	}
}

// ended reports whether every container of a service has exited, with code 0
// unless anyCode. Such a service is a job, or was stopped.
func (s *Service) ended(ctx context.Context, own []engine.Container, anyCode bool) bool {
	for _, c := range own {
		in, err := s.cfg.Engine.InspectContainer(ctx, c.ID)
		if err != nil || in.State != "exited" || in.ExitCode != 0 && !anyCode {
			return false
		}
	}
	return len(own) > 0
}

// pause returns after d, or earlier when the project's containers change.
func (s *Service) pause(ctx context.Context, project string, changes <-chan state.Change, d time.Duration) {
	after := s.cfg.After(d)
	for {
		select {
		case <-ctx.Done():
			return
		case <-after:
			return
		case c, ok := <-changes:
			if !ok {
				changes = nil
				continue
			}
			if c.Project == project || c.Project == "" {
				return
			}
		}
	}
}
