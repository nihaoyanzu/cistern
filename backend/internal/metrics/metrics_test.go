package metrics

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

func gather(t *testing.T) map[string]*dto.MetricFamily {
	t.Helper()
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	out := make(map[string]*dto.MetricFamily, len(families))
	for _, f := range families {
		out[f.GetName()] = f
	}
	return out
}

func TestMetricsRegistered(t *testing.T) {
	// 触发一次写入，确保 CounterVec / GaugeVec 有样本
	RequestsTotal.WithLabelValues("npm", "proxy", "hit").Inc()
	ErrorsTotal.WithLabelValues("upstream").Inc()
	Tasks.WithLabelValues("running", "P0").Set(1)
	CacheUsageRatio.Set(0.5)
	DiskFreeBytes.Set(1024)
	DownloadResumesTotal.Inc()
	InflightGauge.Set(2)
	SchedulerP0Active.Set(1)
	PrefetchPaused.Set(0)
	QueueWaitSeconds.Observe(0.02)

	fams := gather(t)
	for _, name := range []string{
		"cistern_requests_total",
		"cistern_cache_usage_ratio",
		"cistern_disk_free_bytes",
		"cistern_download_resumes_total",
		"cistern_errors_total",
		"cistern_inflight",
		"cistern_scheduler_p0_active",
		"cistern_prefetch_paused",
		"cistern_queue_wait_seconds",
		"cistern_tasks",
	} {
		if _, ok := fams[name]; !ok {
			t.Errorf("metric %q not registered", name)
		}
	}

	// 直方图桶边界
	h := fams["cistern_queue_wait_seconds"]
	if h.GetType() != dto.MetricType_HISTOGRAM {
		t.Fatalf("queue wait type = %v", h.GetType())
	}
	if got := len(h.GetMetric()[0].GetHistogram().GetBucket()); got != 9 {
		t.Fatalf("bucket count = %d", got)
	}
}
