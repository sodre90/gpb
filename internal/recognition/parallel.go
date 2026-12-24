package recognition

import (
	"runtime"
	"sync"
)

// atMost calls do for every index below count, no more than limit at a time, and returns once all
// of them have.
func atMost(limit, count int, do func(int)) {
	var running sync.WaitGroup
	slots := make(chan struct{}, limit)
	for i := range count {
		slots <- struct{}{}
		running.Go(func() {
			defer func() { <-slots }()
			do(i)
		})
	}
	running.Wait()
}

// smallestShare is the fewest comparisons worth a goroutine of their own.
const smallestShare = 4096

// inShares cuts count comparisons between the processors and gathers what each share came to.
func inShares[T any](count int, share func(from, to int) []T) []T {
	workers := min(runtime.GOMAXPROCS(0), count/smallestShare+1)
	results := make([][]T, workers)
	atMost(workers, workers, func(worker int) {
		results[worker] = share(worker*count/workers, (worker+1)*count/workers)
	})
	var all []T
	for _, result := range results {
		all = append(all, result...)
	}
	return all
}
