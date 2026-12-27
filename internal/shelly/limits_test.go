package shelly_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/LukeEvansTech/shelly-operator/internal/shelly"
)

const (
	scheduleJobLimit = 64
	switchLimit      = 16
)

// scheduleListReply builds a Schedule.List reply with n jobs.
func scheduleListReply(n int) string {
	jobs := make([]string, 0, n)
	for i := range n {
		jobs = append(jobs, fmt.Sprintf(
			`{"id":%d,"enable":true,"timespec":"0 0 22 * * *","calls":[{"method":"Switch.Set"}]}`, i+1))
	}
	return `{"id":1,"result":{"jobs":[` + strings.Join(jobs, ",") + `],"rev":1}}`
}

// configReply builds a Shelly.GetConfig reply with a sys section and one
// section for each key.
func configReply(keys []string) string {
	sections := make([]string, 0, len(keys)+1)
	sections = append(sections, `"sys":{}`)
	for _, k := range keys {
		sections = append(sections, fmt.Sprintf(`%q:{"auto_off":false}`, k))
	}
	return `{"id":1,"result":{` + strings.Join(sections, ",") + `}}`
}

// switchKeys returns n switch keys, numbered from first.
func switchKeys(first, n int) []string {
	keys := make([]string, 0, n)
	for i := range n {
		keys = append(keys, fmt.Sprintf("switch:%d", first+i))
	}
	return keys
}

func TestListSchedulesLimit(t *testing.T) {
	// 20 is the number of jobs Shelly documents as the device maximum.
	for _, n := range []int{0, 20, scheduleJobLimit} {
		t.Run(fmt.Sprintf("%d jobs", n), func(t *testing.T) {
			jobs, err := shelly.NewClient(serveReply(t, scheduleListReply(n))).ListSchedules(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if len(jobs) != n {
				t.Errorf("jobs = %d, want %d", len(jobs), n)
			}
		})
	}
	t.Run("one over", func(t *testing.T) {
		c := shelly.NewClient(serveReply(t, scheduleListReply(scheduleJobLimit+1)))
		jobs, err := c.ListSchedules(context.Background())
		if err == nil || !strings.Contains(err.Error(), "65 schedule jobs, more than the limit of 64") {
			t.Fatalf("err = %v, want the job limit", err)
		}
		if jobs != nil {
			t.Errorf("jobs = %d entries, want none", len(jobs))
		}
	})
}

func TestGetConfigSwitchLimit(t *testing.T) {
	cases := []struct {
		name    string
		keys    []string
		wantErr string // "" = accepted
	}{
		{name: "no switch"},
		{name: "four switches", keys: switchKeys(0, 4)},
		{name: "add-on switch", keys: []string{"switch:0", "switch:100"}},
		{name: "at the limit", keys: switchKeys(0, switchLimit)},
		{name: "one over", keys: switchKeys(0, switchLimit+1),
			wantErr: "17 switch components, more than the limit of 16"},
		{name: "one over, add-on ids", keys: switchKeys(100, switchLimit+1),
			wantErr: "17 switch components, more than the limit of 16"},
		{name: "no id", keys: []string{"switch:"}, wantErr: "without a valid id"},
		{name: "leading zero", keys: []string{"switch:01"}, wantErr: "without a valid id"},
		{name: "sign", keys: []string{"switch:+1"}, wantErr: "without a valid id"},
		{name: "negative", keys: []string{"switch:-1"}, wantErr: "without a valid id"},
		{name: "word", keys: []string{"switch:one"}, wantErr: "without a valid id"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := shelly.NewClient(serveReply(t, configReply(tc.keys))).GetConfig(context.Background())
			if tc.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				if len(cfg) != len(tc.keys)+1 {
					t.Errorf("sections = %d, want %d", len(cfg), len(tc.keys)+1)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.wantErr)
			}
			if cfg != nil {
				t.Errorf("config = %v, want none", cfg)
			}
		})
	}
}
