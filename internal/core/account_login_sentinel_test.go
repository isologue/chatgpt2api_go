package core

import (
	"context"
	"os"
	"testing"
	"time"
)

// The optional SDK file is fetched explicitly by the developer, never by a
// normal unit test. No account data or network is used by the Node runner.
func TestLoginSentinelSDKContract(t *testing.T) {
	path := os.Getenv("CORE_TEST_LOGIN_SDK")
	if path == "" {
		t.Skip("requires explicit CORE_TEST_LOGIN_SDK fixture")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	data, err := runLoginSDK(ctx, path, map[string]any{"action": "requirements", "device_id": "test-device", "user_agent": defaultUA, "platform": "Win32", "vendor": "Google Inc.", "language": "en-US", "languages": []string{"en-US", "en"}, "flow": "authorize_continue"})
	if err != nil {
		t.Fatal(err)
	}
	if str(data["request_p"]) == "" {
		t.Fatal("SDK produced no requirements proof")
	}
	payload := map[string]any{"action": "solve", "device_id": "test-device", "user_agent": defaultUA, "platform": "Win32", "vendor": "Google Inc.", "language": "en-US", "languages": []string{"en-US", "en"}, "flow": "authorize_continue", "request_p": str(data["request_p"]), "challenge": map[string]any{"token": "offline-fixture-challenge", "proofofwork": map[string]any{"required": false}, "turnstile": map[string]any{"required": false}, "so": map[string]any{"required": false}}}
	solved, err := runLoginSDK(ctx, path, payload)
	if err != nil {
		t.Fatal(err)
	}
	if str(solved["token"]) == "" && str(solved["final_p"]) == "" {
		t.Fatal("SDK produced no challenge result")
	}
}
