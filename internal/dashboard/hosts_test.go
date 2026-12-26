package dashboard

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func getWithHost(t *testing.T, s *Server, host string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = host
	rec := httptest.NewRecorder()
	s.handler().ServeHTTP(rec, req)
	return rec
}

func TestHostCheckIsOffWithoutAList(t *testing.T) {
	s := newServer(newNamespace(t))
	for _, host := range []string{"other.example.com", "10.0.0.1:8090", "localhost:8090", ""} {
		if rec := getWithHost(t, s, host); rec.Code != http.StatusOK {
			t.Errorf("host %q: status = %d, want 200", host, rec.Code)
		}
	}
}

func TestHostCheckWithAList(t *testing.T) {
	s := newServer(newNamespace(t))
	s.AllowedHosts = ParseHosts("shelly-operator,shelly-operator.home.svc,Shelly.example.com")
	for _, tc := range []struct {
		host string
		want int
	}{
		{"shelly.example.com", http.StatusOK},
		{"SHELLY.example.com:443", http.StatusOK},
		{"shelly.example.com.", http.StatusOK},
		{"shelly-operator:8090", http.StatusOK},
		{"shelly-operator.home.svc:8090", http.StatusOK},
		{"localhost:8090", http.StatusOK},
		{"127.0.0.1:8090", http.StatusOK},
		{"[::1]:8090", http.StatusOK},
		{"[::1]", http.StatusOK},
		{"other.example.com", http.StatusForbidden},
		{"shelly.example.com.other.example.com", http.StatusForbidden},
		{"sub.shelly.example.com", http.StatusForbidden},
		{"localhost.example.com", http.StatusForbidden},
		{"10.0.0.1:8090", http.StatusForbidden},
		{"", http.StatusForbidden},
	} {
		rec := getWithHost(t, s, tc.host)
		if rec.Code != tc.want {
			t.Errorf("host %q: status = %d, want %d", tc.host, rec.Code, tc.want)
		}
		if got := rec.Header().Get("Cache-Control"); got != "private, no-store" {
			t.Errorf("host %q: cache policy = %q", tc.host, got)
		}
	}
}

func TestParseHosts(t *testing.T) {
	if got := ParseHosts(" , "); len(got) != 0 {
		t.Errorf("blank list: got %q, want none", got)
	}
	want := []string{"a.example.com", "b.example.com"}
	if got := ParseHosts("a.example.com, b.example.com,"); !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
