package observatorium

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fakeObservatorium serves canned responses keyed by which recording rule the
// query contains. Like the real API, it only returns operators matching the
// query's name regex.
func fakeObservatorium(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/query", func(w http.ResponseWriter, r *http.Request) {
		query := r.FormValue("query")
		var result string
		switch {
		case strings.Contains(query, "succeeded:total:by_version"):
			result = `{"status":"success","data":{"resultType":"vector","result":[
				{"metric":{"name":"route-monitor-operator","version":"0.1.994-g94185cd"},"value":[1796764509,"7"]},
				{"metric":{"name":"route-monitor-operator","version":"0.1.1008-g211af18"},"value":[1796764509,"5"]},
				{"metric":{"name":"route-monitor-operator","version":"0.1.864-g27d9cae"},"value":[1796764509,"1"]},
				{"metric":{"name":"must-gather-operator","version":"0.1.308-g05025fb"},"value":[1796764509,"1213"]}
			]}}`
		case strings.Contains(query, "total:over_7d"):
			result = `{"status":"success","data":{"resultType":"vector","result":[
				{"metric":{"name":"route-monitor-operator"},"value":[1796764509,"13"]},
				{"metric":{"name":"must-gather-operator"},"value":[1796764509,"1222"]}
			]}}`
		case strings.Contains(query, "failed:total"):
			if strings.Contains(query, "aws-vpce-operator") {
				result = `{"status":"success","data":{"resultType":"vector","result":[
					{"metric":{"name":"aws-vpce-operator"},"value":[1796764509,"2"]}
				]}}`
			} else {
				result = `{"status":"success","data":{"resultType":"vector","result":[]}}`
			}
		case strings.Contains(query, "missing:total"):
			result = `{"status":"success","data":{"resultType":"vector","result":[
				{"metric":{"name":"must-gather-operator"},"value":[1796764509,"1"]}
			]}}`
		default:
			t.Errorf("unexpected query: %s", query)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(result))
	})
	return httptest.NewServer(mux)
}

func TestQueryOperatorStatus(t *testing.T) {
	server := fakeObservatorium(t)
	defer server.Close()

	client := newClientForTests(server.URL, func(context.Context) (string, error) { return "test-token", nil })
	statuses, err := QueryOperatorStatus(context.Background(), client, []string{"route-monitor-operator", "must-gather-operator"}, "production")
	if err != nil {
		t.Fatalf("QueryOperatorStatus: %v", err)
	}

	if len(statuses) != 2 {
		t.Fatalf("expected 2 operators, got %d", len(statuses))
	}

	rmo := statuses[1]
	if rmo.Name != "route-monitor-operator" {
		t.Fatalf("unexpected operator order: %+v", statuses)
	}
	if rmo.Installs7d != 13 {
		t.Errorf("Installs7d = %v, want 13", rmo.Installs7d)
	}
	if len(rmo.Versions) != 3 {
		t.Errorf("Versions = %v, want 3", rmo.Versions)
	}
	if d := rmo.Dominant(); d == nil || d.Version != "0.1.994-g94185cd" || d.Count != 7 {
		t.Errorf("Dominant() = %+v, want 0.1.994-g94185cd (7)", d)
	}
	if got := rmo.DominantPercent(); got < 53.8 || got > 53.9 {
		t.Errorf("DominantPercent() = %v, want ~53.85", got)
	}

	mgo := statuses[0]
	if mgo.Name != "must-gather-operator" || mgo.Missing != 1 {
		t.Errorf("must-gather status = %+v, want Missing=1", mgo)
	}
}

func TestFindBySha(t *testing.T) {
	s := &OperatorStatus{
		Versions: []VersionInstall{
			{Version: "0.1.994-g94185cd", Count: 7},
			{Version: "0.1.1008-g211af18", Count: 5},
		},
	}

	if v := s.FindBySha("94185cd"); v == nil || v.Count != 7 {
		t.Errorf("FindBySha(94185cd) = %+v, want the 94185cd version", v)
	}
	if v := s.FindBySha("211af18"); v == nil || v.Count != 5 {
		t.Errorf("FindBySha(211af18) = %+v, want the 211af18 version", v)
	}
	if v := s.FindBySha("0000000"); v != nil {
		t.Errorf("FindBySha(0000000) = %+v, want nil", v)
	}

	// A full 40-char SHA whose short form is the version suffix must match...
	if v := s.FindBySha("94185cd000000000000000000000000000000000"); v == nil || v.Count != 7 {
		t.Errorf("FindBySha(full 94185cd... sha) = %+v, want the 94185cd version", v)
	}
	// ...but an unrelated full SHA must not.
	if v := s.FindBySha("deadbeef00000000000000000000000000000000"); v != nil {
		t.Errorf("FindBySha(unrelated full sha) = %+v, want nil", v)
	}

	// Non-hexadecimal input must not match a version suffix by prefix.
	if v := s.FindBySha("94185cd-not-a-sha"); v != nil {
		t.Errorf("FindBySha(94185cd-not-a-sha) = %+v, want nil", v)
	}
	if v := s.FindBySha("94185c"); v != nil {
		t.Errorf("FindBySha(94185c) = %+v, want nil (too short)", v)
	}
}

func TestValidSha(t *testing.T) {
	valid := []string{
		"94185cd",
		"94185cd000000000000000000000000000000000",
	}
	for _, sha := range valid {
		if !ValidSha(sha) {
			t.Errorf("ValidSha(%q) = false, want true", sha)
		}
	}

	invalid := []string{
		"",
		"94185c",
		"94185cd-not-a-sha",
		"94185cd0000000000000000000000000000000000",
		"94185CD",
		"zzzzzzz",
	}
	for _, sha := range invalid {
		if ValidSha(sha) {
			t.Errorf("ValidSha(%q) = true, want false", sha)
		}
	}
}

func TestValidateLabelValues(t *testing.T) {
	valid := [][]string{
		{"route-monitor-operator", "must-gather-operator"},
		{"addon-operator"},
	}
	for _, names := range valid {
		if err := validateLabelValues(names, "production"); err != nil {
			t.Errorf("validateLabelValues(%v, production) = %v, want nil", names, err)
		}
	}

	invalid := []struct {
		names   []string
		channel string
	}{
		{[]string{"route-monitor-operator|rbac-permissions-operator"}, "production"},
		{[]string{`route-monitor-operator"`}, "production"},
		{[]string{"route monitor"}, "production"},
		{[]string{"route-monitor-operator"}, "production|staging"},
		{[]string{"route-monitor-operator"}, ""},
	}
	for _, tc := range invalid {
		if err := validateLabelValues(tc.names, tc.channel); err == nil {
			t.Errorf("validateLabelValues(%v, %q) = nil, want an error", tc.names, tc.channel)
		}
	}
}

func TestQueryErrorPropagation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"failed to find token","status":"error"}`))
	}))
	defer server.Close()

	client := newClientForTests(server.URL, func(context.Context) (string, error) { return "test-token", nil })
	if _, err := QueryOperatorStatus(context.Background(), client, nil, "production"); err == nil {
		t.Fatal("expected an error from a 401 response, got nil")
	}
}
