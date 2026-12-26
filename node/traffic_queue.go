package node

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/emperorkingdom/hello-world/api/panel"
	log "github.com/sirupsen/logrus"
)

type trafficBatch struct {
	Key  string
	Rows []panel.UserTraffic
}

// Keep one immutable in-flight batch plus one accumulator, not one
// allocation per failed interval during a long outage.
type trafficQueue struct {
	Retry   *trafficBatch
	Waiting []panel.UserTraffic
}

// Caller holds mu. The detached queue belongs to the single reporter.
// Node changes can still drain new counters while its POST is in flight.
func (c *Controller) takeTraffic(fresh []panel.UserTraffic) trafficQueue {
	q := trafficQueue{Retry: c.retryTraffic}
	switch {
	case len(fresh) == 0:
		q.Waiting = c.pendingTraffic
	case len(c.pendingTraffic) == 0:
		// The wire encoder already combines duplicate UIDs. Keep a detached
		// snapshot for retries even if a third-party core reuses its slice.
		q.Waiting = slices.Clone(fresh)
	default:
		q.Waiting = mergeTraffic(c.pendingTraffic, fresh)
	}
	c.retryTraffic, c.pendingTraffic = nil, nil
	return q
}

func (c *Controller) pushTraffic(q *trafficQueue) error {
	recovering := q.Retry != nil
	for q.Retry != nil || len(q.Waiting) > 0 {
		if q.Retry == nil {
			q.Retry = &trafficBatch{Key: rand.Text(), Rows: q.Waiting}
			q.Waiting = nil
		}
		if err := c.apiClient.ReportTrafficBatch(q.Retry.Rows, q.Retry.Key); err != nil {
			return errors.Join(fmt.Errorf("push traffic: %w", err), c.saveTraffic(q))
		}
		log.WithField("node", c.apiClient.NodeId).Infof("Report %d users traffic", len(q.Retry.Rows))
		q.Retry = nil
		if recovering {
			// Clear the acknowledged batch before sending new traffic. If we
			// restart between the two POSTs, only the unreported rows remain.
			if len(q.Waiting) > 0 {
				q.Retry = &trafficBatch{Key: rand.Text(), Rows: q.Waiting}
				q.Waiting = nil
			}
			if err := c.saveTraffic(q); err != nil {
				return err
			}
		}
	}
	return nil
}

// Persistence is opt-in. A file belongs to one node on one panel and
// contains only traffic counts, numeric user IDs and a retry key.
func (c *Controller) trafficFile() string {
	if c.Options == nil || c.TrafficStateDir == "" {
		return ""
	}
	id := fmt.Sprintf("%s\x00%s\x00%d", c.apiClient.APIHost, c.apiClient.NodeType, c.apiClient.NodeId)
	return filepath.Join(c.TrafficStateDir, fmt.Sprintf("pending-%x.json", sha256.Sum256([]byte(id))))
}

func (c *Controller) saveTraffic(q *trafficQueue) error {
	name := c.trafficFile()
	if name == "" {
		return nil
	}
	if q.Retry == nil {
		if err := os.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove traffic checkpoint: %w", err)
		}
		return nil
	}
	data, err := json.Marshal(q)
	if err != nil {
		return err
	}
	if err = writeFileAtomic(name, data, 0600); err != nil {
		return fmt.Errorf("save traffic checkpoint: %w", err)
	}
	return nil
}

func (c *Controller) restoreTraffic() error {
	name := c.trafficFile()
	if name == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
		return err
	}
	data, err := os.ReadFile(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var q trafficQueue
	if err = json.Unmarshal(data, &q); err != nil {
		return err
	}
	if q.Retry == nil || q.Retry.Key == "" || len(q.Retry.Rows) == 0 {
		return errors.New("invalid traffic checkpoint")
	}
	c.retryTraffic, c.pendingTraffic = q.Retry, q.Waiting
	return nil
}
