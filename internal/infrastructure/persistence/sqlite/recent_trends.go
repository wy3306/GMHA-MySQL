package sqlite

import (
	"encoding/json"
	"sort"
	"sync"
	"time"

	hb "gmha/internal/domain/heartbeat"
)

// Keep chart data private to this Manager. Limits apply across all agents.
// Serialized entries avoid retaining a collector's entire object graph.
type trendEntry struct {
	key, machine, cluster, name, instance string
	at                                    time.Time
	data                                  []byte
}

type trendBuffer struct {
	mu            sync.RWMutex
	entries       []trendEntry
	keys          map[string]bool
	bytes, budget int
}

func (b *trendBuffer) add(items []trendEntry) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.keys == nil {
		b.keys = make(map[string]bool)
	}
	for _, e := range items {
		if len(e.data) > b.budget || (e.key != "" && b.keys[e.key]) {
			continue
		}
		for len(b.entries) >= 50000 || b.bytes+len(e.data) > b.budget {
			first := b.entries[0]
			delete(b.keys, first.key)
			b.bytes -= len(first.data)
			b.entries[0] = trendEntry{}
			b.entries = b.entries[1:]
		}
		b.entries = append(b.entries, e)
		if e.key != "" {
			b.keys[e.key] = true
		}
		b.bytes += len(e.data)
	}
}

func (b *trendBuffer) find(cluster, machine, name, instance string, start, end time.Time) [][]byte {
	b.mu.RLock()
	defer b.mu.RUnlock()
	var out [][]byte
	for _, e := range b.entries {
		if e.cluster != cluster || e.name != name || (machine != "" && e.machine != machine) || (instance != "" && e.instance != instance) || e.at.Before(start) || (!end.IsZero() && e.at.After(end)) {
			continue
		}
		out = append(out, e.data)
	}
	return out
}

func (b *trendBuffer) forget(machine string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	keep := b.entries[:0]
	for _, e := range b.entries {
		if e.machine == machine {
			delete(b.keys, e.key)
			b.bytes -= len(e.data)
		} else {
			keep = append(keep, e)
		}
	}
	clear(b.entries[len(keep):])
	b.entries = keep
}

type recentTrends struct{ samples, snapshots trendBuffer }

func (r *HeartbeatRepository) EnableRecentTrends() {
	r.recent = &recentTrends{samples: trendBuffer{budget: 32 << 20}, snapshots: trendBuffer{budget: 8 << 20}}
}

func (c *recentTrends) split(items []hb.MetricSample) ([]hb.MetricSample, error) {
	var durable []hb.MetricSample
	batch := make([]trendEntry, 0, len(items))
	for _, v := range items {
		if !v.Success {
			durable = append(durable, v)
			continue
		}
		data, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		labels, _ := json.Marshal(v.Labels)
		batch = append(batch, trendEntry{metricSampleKey(v, string(labels)), v.MachineID, v.ClusterID, v.MetricName, v.Instance, v.CollectedAt, data})
	}
	c.samples.add(batch)
	return durable, nil
}

func (c *recentTrends) mergeSamples(out []hb.MetricSample, q hb.MetricSampleQuery, limit int) ([]hb.MetricSample, error) {
	seen := make(map[string]bool, len(out))
	for _, v := range out {
		labels, _ := json.Marshal(v.Labels)
		seen[metricSampleKey(v, string(labels))] = true
	}
	for _, data := range c.samples.find(q.ClusterID, q.MachineID, q.Metric, q.Instance, q.StartAt, q.EndAt) {
		var v hb.MetricSample
		if err := json.Unmarshal(data, &v); err != nil {
			return nil, err
		}
		labels, _ := json.Marshal(v.Labels)
		if !seen[metricSampleKey(v, string(labels))] {
			out = append(out, v)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CollectedAt.Before(out[j].CollectedAt) })
	return out[:min(len(out), limit)], nil
}

func (c *recentTrends) mergeSnapshots(out []hb.MetricSnapshot, cluster string, start, end time.Time, limit int) ([]hb.MetricSnapshot, error) {
	for _, data := range c.snapshots.find(cluster, "", "", "", start, end) {
		var v hb.MetricSnapshot
		if err := json.Unmarshal(data, &v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CollectedAt.Before(out[j].CollectedAt) })
	if len(out) > limit && !end.IsZero() {
		return out[len(out)-limit:], nil
	}
	return out[:min(len(out), limit)], nil
}
