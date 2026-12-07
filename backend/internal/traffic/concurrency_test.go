package traffic

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestConcurrentRecordAndSnapshot(t *testing.T) {
	r := newRecorder(t)

	const workers = 12
	const perWorker = 200
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				r.AddDownload(int64(i))
				r.AddUpload(int64(w))
				r.Record(Access{
					At: time.Now(), IP: "10.0.0.1", Method: "GET",
					Path: fmt.Sprintf("/p/%d/%d", w, i), Platform: "pypi", Bytes: int64(i),
					Cache: "hit", Status: "ok",
				})
			}
		}(w)
	}
	stop := make(chan struct{})
	var reader sync.WaitGroup
	for i := 0; i < 4; i++ {
		reader.Add(1)
		go func() {
			defer reader.Done()
			for {
				select {
				case <-stop:
					return
				default:
					_ = r.Snapshot()
					_ = r.SnapshotRates()
					_, _ = r.ListAccess(1, 50, "")
					_, _ = r.HitMissByPlatform()
					_ = r.AccessPlatforms()
				}
			}
		}()
	}
	wg.Wait()
	close(stop)
	reader.Wait()

	s := r.Snapshot()
	wantDown := int64(0)
	for i := 0; i < perWorker; i++ {
		wantDown += int64(i)
	}
	wantDown *= workers
	if s.UpstreamTotal != wantDown {
		t.Fatalf("upstream total = %d, want %d", s.UpstreamTotal, wantDown)
	}
	if len(s.Recent) > maxAccess {
		t.Fatalf("recent = %d, want <= %d", len(s.Recent), maxAccess)
	}
}

func TestConcurrentCloseIdempotent(t *testing.T) {
	r := New(nil)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Close 必须幂等，避免多路退出路径重复关闭 channel 触发 panic
			r.Close()
			r.Close()
		}()
	}
	wg.Wait()
}

func TestRecordTrimsAndNormalizes(t *testing.T) {
	r := newRecorder(t)
	r.Record(Access{Platform: "pypi", Path: "/x", Bytes: 10, Cache: "MISS"})
	r.Record(Access{Platform: "npm", Path: "/y", Bytes: 20, Cache: "miss"})
	r.Record(Access{Platform: "pypi", Path: "/z", Bytes: 30, Cache: "hit"})
	r.Record(Access{Platform: "pypi", Path: "/w", Bytes: 40, Cache: ""}) // 未分类不计入
	hits, misses := r.HitMissByPlatform()
	if misses["pypi"] != 1 || misses["npm"] != 1 {
		t.Fatalf("misses = %v", misses)
	}
	if hits["pypi"] != 1 || len(hits) != 1 {
		t.Fatalf("hits = %v", hits)
	}
	platforms := r.AccessPlatforms()
	if len(platforms) < 2 {
		t.Fatalf("platforms = %v", platforms)
	}
}

func BenchmarkAddDownloadParallel(b *testing.B) {
	r := New(nil)
	b.Cleanup(r.Close)
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			r.AddDownload(4096)
		}
	})
}

func BenchmarkRecordAccess(b *testing.B) {
	r := New(nil)
	b.Cleanup(r.Close)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		r.Record(Access{
			At: time.Now(), IP: "127.0.0.1", Method: "GET", Path: "/packages/x.whl",
			Platform: "pypi", Bytes: 1024, Cache: "hit", Status: "ok",
		})
	}
}

func BenchmarkSnapshot(b *testing.B) {
	r := New(nil)
	b.Cleanup(r.Close)
	for i := 0; i < maxAccess; i++ {
		r.Record(Access{Platform: "pypi", Path: "/x", Bytes: 1, Cache: "hit"})
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = r.Snapshot()
	}
}
