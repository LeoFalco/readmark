package login

import (
	"bytes"
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"

	"github.com/LeoFalco/hub/internal/db/dbtest"
)

func TestConcurrentFirstLoginsRespectMaxTenants(t *testing.T) {
	d := dbtest.Open(t)
	d.Reset(t)
	s, err := New(Config{Pool: d.App, BaseURL: "http://hub.test", SessionKey: bytes.Repeat([]byte{1}, 32), MaxTenants: 2})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = s.findOrCreate(context.Background(), "fake", Identity{ProviderUserID: "race-" + strconv.Itoa(i)})
		}()
	}
	wg.Wait()
	ok := 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case !errors.Is(err, ErrTenantLimit):
			t.Fatalf("unexpected error: %v", err)
		}
	}
	var n int
	d.Admin.QueryRow(context.Background(), "SELECT count(*) FROM tenants").Scan(&n)
	if ok != 2 || n != 2 {
		t.Fatalf("%d logins succeeded and %d tenants exist, want 2", ok, n)
	}
}
