package login_test

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"testing"

	"github.com/LeoFalco/readmark/internal/login"
	"github.com/LeoFalco/readmark/internal/login/logintest"
)

func TestConcurrentFirstLoginsRespectMaxTenants(t *testing.T) {
	e := newEnv(t, 2)
	// Take every login up to the provider's redirect back, then run the callbacks, which create
	// the accounts, at the same time.
	type attempt struct {
		c        *http.Client
		callback string
	}
	attempts := make([]attempt, 8)
	for i := range attempts {
		e.fake.SetUser(login.Identity{ProviderUserID: "race-" + strconv.Itoa(i)})
		c := logintest.NoRedirectClient(t)
		next := e.srv.URL + "/login/fake"
		for range 2 { // the service's redirect to the provider, then the provider's redirect back
			resp, err := c.Get(next)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusFound {
				t.Fatalf("GET %s: status %d", next, resp.StatusCode)
			}
			next = resp.Header.Get("Location")
		}
		attempts[i] = attempt{c, next}
	}
	codes := make([]int, len(attempts))
	var wg sync.WaitGroup
	for i, a := range attempts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := a.c.Get(a.callback)
			if err != nil {
				t.Error(err)
				return
			}
			resp.Body.Close()
			codes[i] = resp.StatusCode
		}()
	}
	wg.Wait()
	signedIn := 0
	for i, code := range codes {
		switch code {
		case http.StatusFound:
			signedIn++
			if code, _ := e.whoami(t, attempts[i].c); code != http.StatusOK {
				t.Errorf("login %d was redirected but has no session: %d", i, code)
			}
		case http.StatusForbidden:
		default:
			t.Errorf("login %d: status %d", i, code)
		}
	}
	var tenants int
	if err := e.d.Admin.QueryRow(context.Background(), "SELECT count(*) FROM tenants").Scan(&tenants); err != nil {
		t.Fatal(err)
	}
	if signedIn != 2 || tenants != 2 {
		t.Fatalf("%d logins succeeded and %d tenants exist, want 2", signedIn, tenants)
	}
}
