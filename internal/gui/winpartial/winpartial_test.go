package winpartial

import "testing"

func TestApplyDefault(t *testing.T) {
	tests := []struct {
		name    string
		initial map[string]string
		wantVal string
		wantSet bool
	}{
		{
			name:    "unset defaults to 0",
			initial: map[string]string{},
			wantVal: "0",
			wantSet: true,
		},
		{
			name:    "explicit 1 is preserved",
			initial: map[string]string{"MYGO_PARTIAL": "1"},
			wantVal: "1",
			wantSet: false,
		},
		{
			name:    "explicit empty value is preserved",
			initial: map[string]string{"MYGO_PARTIAL": ""},
			wantVal: "",
			wantSet: false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env := make(map[string]string, len(tc.initial))
			for k, v := range tc.initial {
				env[k] = v
			}
			called := false
			applyDefault(
				func(k string) (string, bool) { v, ok := env[k]; return v, ok },
				func(k, v string) error { called = true; env[k] = v; return nil },
			)
			if called != tc.wantSet {
				t.Fatalf("set called = %v, want %v", called, tc.wantSet)
			}
			if got := env["MYGO_PARTIAL"]; got != tc.wantVal {
				t.Fatalf("MYGO_PARTIAL = %q, want %q", got, tc.wantVal)
			}
		})
	}
}
