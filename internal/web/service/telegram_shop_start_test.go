package service

import "testing"

func TestShopAllowsAutomaticStart(t *testing.T) {
	tests := []struct {
		name, status string
		want         bool
	}{
		{"enabled", `{"installed":true,"running":false,"bot_status":"botstatuson"}`, true},
		{"explicitly stopped", `{"installed":true,"running":false,"bot_status":"botstatusoff"}`, false},
		{"v2.10.14 helper omitted intent", `{"installed":true,"running":false}`, false},
		{"database unavailable", `{"installed":true,"running":false,"bot_status":""}`, false},
		{"invalid output", `not JSON`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := shopIntent([]byte(tt.status)) == "botstatuson"; got != tt.want {
				t.Fatalf("automatic start = %v, want %v", got, tt.want)
			}
		})
	}
}
