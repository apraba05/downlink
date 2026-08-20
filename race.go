package main

import (
	"context"
	"errors"
	"sync"
)

var errRateLimited = errors.New("rate limited")
var errAllFailed = errors.New("all backends failed")

type raceResult struct {
	resp    *chatResponse
	backend string
	err     error
}

// raceBackends fires eligible backends concurrently and returns the first
// successful response, canceling the rest via context.
func raceBackends(ctx context.Context, backends []Backend, body []byte) (*chatResponse, string, error) {
	if len(backends) == 0 {
		return nil, "", errAllFailed
	}
	if len(backends) == 1 {
		resp, err := callBackend(ctx, backends[0], body)
		return resp, backends[0].Name, err
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	ch := make(chan raceResult, len(backends))
	var wg sync.WaitGroup
	for _, b := range backends {
		wg.Add(1)
		go func(b Backend) {
			defer wg.Done()
			resp, err := callBackend(ctx, b, body)
			ch <- raceResult{resp: resp, backend: b.Name, err: err}
		}(b)
	}

	go func() {
		wg.Wait()
		close(ch)
	}()

	var errs []error
	for r := range ch {
		if r.err == nil && r.resp != nil {
			cancel() // stop the losers
			// drain remaining so goroutines can exit
			go func() {
				for range ch {
				}
			}()
			return r.resp, r.backend, nil
		}
		errs = append(errs, r.err)
	}
	return nil, "", errors.Join(append([]error{errAllFailed}, errs...)...)
}
