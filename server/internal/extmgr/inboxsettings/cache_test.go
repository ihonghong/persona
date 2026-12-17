package inboxsettings

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
)

type singleStore map[string]json.RawMessage

func (s singleStore) Setting(_ context.Context, k string, out any) (bool, error) {
	v, ok := s[k]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(v, out)
}

type batchFunc func(context.Context, []string) (map[string]json.RawMessage, error)

func (f batchFunc) Settings(ctx context.Context, keys []string) (map[string]json.RawMessage, error) {
	return f(ctx, keys)
}
func (batchFunc) Setting(context.Context, string, any) (bool, error) { panic("unexpected single read") }

func TestInboxConfigFallback(t *testing.T) {
	var c Cache
	s := singleStore{"key": json.RawMessage("true")}
	keys := []string{"missing", "key"}
	v, err := c.Read(t.Context(), s, keys, true)
	if err != nil || len(v) != 1 || string(v["key"]) != "true" {
		t.Fatalf("fallback: %v %v", v, err)
	}
	s["key"] = json.RawMessage("false")
	for _, cached := range []bool{true, false} {
		v, err = c.Read(t.Context(), s, keys, cached)
		if err != nil || (string(v["key"]) == "true") != cached {
			t.Fatalf("cached %v: %v %v", cached, v, err)
		}
	}
}

func TestInboxConfigFailedReads(t *testing.T) {
	var c Cache
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	failure := errors.New("unavailable")
	calls := 0
	s := batchFunc(func(context.Context, []string) (map[string]json.RawMessage, error) {
		calls++
		switch calls {
		case 1:
			return nil, failure
		case 2:
			cancel()
		}
		return Values{"key": json.RawMessage("true")}, nil
	})
	for _, want := range []error{failure, context.Canceled, nil} {
		if want == nil {
			ctx = t.Context()
		}
		if _, err := c.Read(ctx, s, []string{"key"}, true); !errors.Is(err, want) {
			t.Fatalf("got %v want %v", err, want)
		}
	}
	if calls != 3 {
		t.Fatalf("calls %d", calls)
	}
}

func TestInboxConfigInvalidateDuringRead(t *testing.T) {
	var c Cache
	started, resume := make(chan struct{}), make(chan struct{})
	keys := []string{"key"}
	var first sync.Once
	s := batchFunc(func(context.Context, []string) (map[string]json.RawMessage, error) {
		old := false
		first.Do(func() { old = true; close(started) })
		if old {
			<-resume
			return Values{"key": json.RawMessage("false")}, nil
		}
		return Values{"key": json.RawMessage("true")}, nil
	})
	done := make(chan error, 1)
	go func() { _, err := c.Read(t.Context(), s, keys, true); done <- err }()
	<-started
	c.Invalidate()
	close(resume)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	v, err := c.Read(t.Context(), s, keys, true)
	if err != nil || string(v["key"]) != "true" {
		t.Fatalf("old result republished: %v %v", v, err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 100 {
				c.Invalidate()
				v, err := c.Read(t.Context(), s, keys, true)
				if err != nil || string(v["key"]) != "true" {
					t.Errorf("read: %v %v", v, err)
					return
				}
			}
		})
	}
	wg.Wait()
}
