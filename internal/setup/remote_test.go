package setup

import (
	"testing"

	"github.com/Mag1cFall/AIStudio2API/internal/config"
)

// TestSetupRemoteOrigin 验证远程地址只接受 HTTPS origin 与本机 HTTP
func TestSetupRemoteOrigin(t *testing.T) {
	for raw, want := range map[string]string{
		"https://example.com":       "https://example.com",
		"https://example.com:8443/": "https://example.com:8443",
		"http://127.0.0.1:2048":     "http://127.0.0.1:2048",
		"http://localhost:2048":     "http://localhost:2048",
		"http://[::1]:2048":         "http://[::1]:2048",
		"http://192.168.1.2:2048":   "",
		"http://example.com":        "",
		"https://example.com/api":   "",
		"https://u:p@example.com":   "",
		"https://example.com?a=1":   "",
		"example.com":               "",
	} {
		got, err := remoteOrigin(raw)
		if want == "" && err == nil || want != "" && (err != nil || got != want) {
			t.Errorf("remoteOrigin(%q) = %q, %v", raw, got, err)
		}
	}
	if _, err := parseSetupFlags([]string{"--token", "abc"}, config.Config{}); err == nil {
		t.Fatal("没有 --remote 时接受了 --token")
	}
	if _, err := parseSetupFlags([]string{"--credentials-stdin"}, config.Config{}); err == nil {
		t.Fatal("独立凭据输入没有要求 --login")
	}
	if _, err := parseSetupFlags([]string{"--login", "--credentials-stdin", "--export-state", "state.json"}, config.Config{}); err != nil {
		t.Fatalf("Camoufox 自动登录与本地状态导出参数无效: %v", err)
	}
	if _, err := parseSetupFlags([]string{"--login", "--credentials-stdin", "--export-state", "state.json", "--remote", "https://example.com"}, config.Config{}); err == nil {
		t.Fatal("允许自动登录状态导出与远端直接导入同时使用")
	}
}
