package core

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// 仅显式提供临时夹具时调用真实上游；不连接生产数据库或回写账号。
func TestLiveImagePrepareCompatibility(t *testing.T) {
	path := os.Getenv("CORE_LIVE_PREPARE_FIXTURE")
	if path == "" {
		t.Skip("requires explicit disposable account fixture")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal("cannot read live fixture")
	}
	var fixture struct {
		Accounts    []Account                  `json:"accounts"`
		Settings    map[string]json.RawMessage `json:"settings"`
		Environment map[string]string          `json:"environment"`
	}
	if json.Unmarshal(raw, &fixture) != nil || len(fixture.Accounts) == 0 || len(fixture.Accounts) > 3 {
		t.Fatal("invalid live fixture")
	}
	c := testConfig(t)
	c.ProxyURL = fixture.Environment["CORE_PROXY_URL"]
	if profile := fixture.Environment["CORE_TLS_PROFILE"]; profile != "" {
		c.TLSProfile = profile
	}
	c.UpstreamURL = fixture.Environment["CORE_UPSTREAM_URL"]
	if c.UpstreamURL == "" {
		c.UpstreamURL = "https://chatgpt.com"
	}
	c.SSETimeout = 80 * time.Second
	c.PollTimeout = 10 * time.Second
	c.TotalTimeout = 150 * time.Second
	c.DownloadTimeout = 20 * time.Second
	c.MetadataTimeout = 30 * time.Second
	c.Freshness = 24 * time.Hour
	c.MaxImageBytes = 20 << 20
	// 只继承代理出口，使用单并发、内存存储和临时图片目录。
	if value, ok := fixture.Settings["CORE_PROXY"]; ok && string(value) != "null" {
		c, err = applySettingValues(c, map[string]json.RawMessage{"CORE_PROXY": value})
		if err != nil {
			t.Fatal("invalid proxy fixture")
		}
	}
	accounts := fixture.Accounts
	for i := range accounts {
		accounts[i].Enabled = true
		accounts[i].VerifiedAt = time.Now()
		accounts[i].Score = 50
		accounts[i].RefreshToken = ""
		accounts[i].IDToken = ""
		accounts[i].RateLimitedUntil = time.Time{}
		accounts[i].AvailableAt = time.Time{}
	}
	store := newMemoryStore()
	pool := NewPool(accounts, 1)
	n, err := NewNative(c, pool, store)
	if err != nil {
		t.Fatal("cannot create isolated native client")
	}
	defer n.Close()
	var reference *editInput
	for i, account := range accounts {
		t.Run(fmt.Sprintf("sample-%d", i+1), func(t *testing.T) {
			req := Request{Prompt: "Generate a simple studio photograph of a blue ceramic cup on a cream background. No text.", Model: "gpt-image-2", UpstreamModel: "gpt-6", N: 1, Quality: "auto", Size: "1024x1024", Format: "url"}
			if i == 1 && reference != nil {
				req.Prompt = "Edit the supplied reference image: change only the blue cup to red, preserve its shape and background."
				req.inputs = []editInput{*reference}
			}
			ctx, cancel := context.WithTimeout(context.Background(), c.TotalTimeout)
			defer cancel()
			diagnostic := &ImageDiagnostics{}
			ctx = context.WithValue(ctx, imageDiagnosticsKey{}, diagnostic)
			started := time.Now()
			images, genErr := n.generateOnce(ctx, account, req, map[string]float64{})
			summary := map[string]any{"sample": i + 1, "duration_ms": time.Since(started).Milliseconds(), "image_count": len(images), "is_edit": len(req.inputs) > 0}
			if diagnostic.Prepare != nil {
				summary["prepare"] = diagnostic.Prepare
			}
			if diagnostic.Stream != nil {
				summary["stream_http"] = diagnostic.Stream.HTTPStatus
				summary["stream_end"] = diagnostic.Stream.EndReason
			}
			if genErr != nil {
				summary["error_code"] = AsError(genErr).Code
			}
			encoded, _ := json.Marshal(summary)
			t.Log(string(encoded))
			if genErr != nil || len(images) != 1 {
				t.Error("live image did not complete; see sanitized diagnostic")
				return
			}
			if diagnostic.Prepare == nil || diagnostic.Prepare.HTTPStatus != 200 {
				t.Fatal("missing live prepare result")
			}
			if i == 0 {
				imagePath := filepath.Join(c.ImageDir, images[0].Name)
				f, openErr := os.Open(imagePath)
				if openErr != nil {
					t.Fatal("missing local generated image")
				}
				defer f.Close()
				input, inputErr := writeEditInput(ctx, f, -1, filepath.Join(c.ImageDir, "probe-reference"), false, c.MaxImageBytes, Err(502, "probe_read_failed", "probe read failed"))
				if inputErr != nil {
					t.Fatal("cannot prepare generated reference")
				}
				reference = &input
			}
		})
	}
}
