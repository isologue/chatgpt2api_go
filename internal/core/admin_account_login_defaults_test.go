package core

import "testing"

func TestPasswordLoginRequestDefaults(t *testing.T) {
	tests := []struct {
		name        string
		input       passwordLoginRequest
		concurrency int
		timeout     int64
	}{
		{"omitted options", passwordLoginRequest{}, 3, 180},
		{"explicit options", passwordLoginRequest{Concurrency: 7, TimeoutSeconds: 240}, 7, 240},
		{"default concurrency only", passwordLoginRequest{TimeoutSeconds: 90}, 3, 90},
		{"default timeout only", passwordLoginRequest{Concurrency: 1}, 1, 180},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.input.setDefaults()
			if tt.input.Concurrency != tt.concurrency || tt.input.TimeoutSeconds != tt.timeout {
				t.Fatalf("got concurrency=%d timeout=%d; want concurrency=%d timeout=%d", tt.input.Concurrency, tt.input.TimeoutSeconds, tt.concurrency, tt.timeout)
			}
		})
	}
}
