package daemon_test

import (
	"context"
	"fmt"
	"testing"

	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/testutil/fixture"
	"wefthq.dev/weft/internal/testutil/fixture/daemonqueue"
)

func BenchmarkAdapterLeaseAck(b *testing.B) {
	b.ReportAllocs()
	ctx := context.Background()

	provider := fixture.NewQueueProvider()
	seedAdapterBenchmarkWidgets(b, ctx, provider, 0, adapterBenchmarkChunk)
	queue := daemonqueue.New(provider)

	b.ResetTimer()
	nextSeed := adapterBenchmarkChunk
	for i := 0; i < b.N; i++ {
		lease, err := queue.Lease(ctx, daemon.FrontierWindow{})
		if err != nil {
			b.Fatalf("Lease: %v", err)
		}
		if err := queue.Ack(ctx, lease.LeaseToken); err != nil {
			b.Fatalf("Ack: %v", err)
		}
		if nextSeed < b.N && (i+1)%adapterBenchmarkChunk == 0 {
			b.StopTimer()
			next := nextSeed + adapterBenchmarkChunk
			if next > b.N {
				next = b.N
			}
			seedAdapterBenchmarkWidgets(b, ctx, provider, nextSeed, next)
			nextSeed = next
			b.StartTimer()
		}
	}
}

const adapterBenchmarkChunk = 256

func seedAdapterBenchmarkWidgets(b *testing.B, ctx context.Context, provider *fixture.QueueProvider, start, end int) {
	b.Helper()
	for i := start; i < end; i++ {
		widget := fixture.NewWidget(fmt.Sprintf("bench-widget-%d", i), "Benchmark Widget", "green")
		if err := provider.Add(ctx, widget); err != nil {
			b.Fatalf("Add: %v", err)
		}
	}
}
