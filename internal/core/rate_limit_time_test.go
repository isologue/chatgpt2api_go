package core

import (
	http "github.com/bogdanfinn/fhttp"
	"testing"
	"time"
)

func TestRateLimitCalendarRecovery(t *testing.T) {
	now := time.Date(2026, 12, 10, 17, 44, 0, 0, rateLimitZone)
	for _, tc := range []struct{ text, want, source string }{
		{"明天 07:52 后 会有更多额度可用", "2026-12-11T07:52:00+08:00", "message-time"},
		{"今天 19:20 后", "2026-12-10T19:20:00+08:00", "message-time"},
		{"后天 00:01 后", "2026-12-12T00:01:00+08:00", "message-time"},
		{"额度将于 12月16日 恢复", "2026-12-16T00:00:00+08:00", "message-date"},
		{"2026年12月16日 16:12 后", "2026-12-16T16:12:00+08:00", "message-time"},
		{"16:12 后可用", "2026-12-11T16:12:00+08:00", "message-time"},
		{"19:12 后可用", "2026-12-10T19:12:00+08:00", "message-time"},
		{"1月2日恢复", "2027-01-02T00:00:00+08:00", "message-date"},
		{"tomorrow at 07:52", "2026-12-11T07:52:00+08:00", "message-time"},
	} {
		t.Run(tc.text, func(t *testing.T) {
			got, source, ok := rateLimitMessageTime(tc.text, now)
			if !ok || got.Format(time.RFC3339) != tc.want || source != tc.source {
				t.Fatalf("got=%v source=%s ok=%v", got, source, ok)
			}
		})
	}
	for _, text := range []string{"今天 07:52 后", "明天 29:00", "明天 07:99", "2月30日", "2026年2月10日", "try again later", "12月99日", "2027年13月1日"} {
		if at, _, ok := rateLimitMessageTime(text, now); ok {
			t.Fatalf("invented time for %s: %s", text, at)
		}
	}
	future := now.Add(24 * time.Hour)
	a := accountAvailabilityFromFields(map[string]any{"enabled": true, "rate_limited_until": future, "rate_limit_source": "message-date"}, now)
	if a.Status != "rate_limited" || a.RecoveryPrecision != "date" {
		t.Fatal(a)
	}
}

func TestRateLimitRetryAfterTakesPrecedence(t *testing.T) {
	duration, source, _, _ := rateLimitCooldown(map[string]any{"error": map[string]any{"message": "try again in 24 hours, 明天 07:52 后"}}, nil, http.Header{"Retry-After": []string{"120"}})
	if source != "retry-after" || duration != 3*time.Minute {
		t.Fatal(source, duration)
	}
	duration, source, _, _ = rateLimitCooldown(map[string]any{"error": map[string]any{"message": "明天 07:52 后"}}, nil)
	if source != "message-time" || duration <= time.Minute {
		t.Fatal(source, duration)
	}
}
