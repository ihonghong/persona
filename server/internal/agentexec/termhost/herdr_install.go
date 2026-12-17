package termhost

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

// HerdrTarget is herdr's name for this machine in its release assets.
func HerdrTarget(goos, goarch string) (string, bool) {
	o := map[string]string{"linux": "linux", "darwin": "macos"}[goos]
	a := map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[goarch]
	if o == "" || a == "" {
		return "", false
	}
	return o + "-" + a, true
}

// InstallHerdr downloads the pinned herdr for this machine into installDir, checks its sha256 and makes it the herdr
// command there; it returns the path. The binary only lands under its name once checked: a broken download leaves
// nothing behind. The release version, per-target digests, URL builder and install directory are injected by the node,
// which owns the pinned release configuration and test seams.
func InstallHerdr(ctx context.Context, version string, sha256ByTarget map[string]string,
	urlFor func(version, target string) string, installDir func() (string, error), installTimeout time.Duration) (string, error) {
	target, ok := HerdrTarget(runtime.GOOS, runtime.GOARCH)
	want := sha256ByTarget[target]
	if !ok || want == "" {
		return "", fmt.Errorf("herdr %s 没有 %s/%s 的安装包，没法自动装：请在这台电脑上手动安装 herdr（https://herdr.dev）",
			version, runtime.GOOS, runtime.GOARCH)
	}
	dir, err := installDir()
	if err != nil {
		return "", fmt.Errorf("没装上 herdr：找不到安装目录：%w", err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("没装上 herdr：建不了 %s：%w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".herdr-install-*")
	if err != nil {
		return "", fmt.Errorf("没装上 herdr：%s 写不进去：%w", dir, err)
	}
	defer os.Remove(tmp.Name()) // gone once renamed
	defer tmp.Close()
	src := urlFor(version, target)
	if err := DownloadHerdr(ctx, version, src, tmp, installTimeout); err != nil {
		return "", err
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return "", fmt.Errorf("没装上 herdr：%w", err)
	}
	sum := sha256.New()
	if _, err := io.Copy(sum, tmp); err != nil {
		return "", fmt.Errorf("没装上 herdr：%w", err)
	}
	if got := hex.EncodeToString(sum.Sum(nil)); got != want {
		return "", fmt.Errorf("下载的 herdr %s 校验不对（sha256 %s，应为 %s），没有安装", version, got, want)
	}
	if err := tmp.Chmod(0o755); err != nil {
		return "", fmt.Errorf("没装上 herdr：%w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("没装上 herdr：%w", err)
	}
	path := filepath.Join(dir, "herdr")
	if err := os.Rename(tmp.Name(), path); err != nil {
		return "", fmt.Errorf("没装上 herdr：%w", err)
	}
	return path, nil
}

// DownloadHerdr writes src's body to w. Its errors say what the user can do: a machine that cannot reach GitHub
// usually needs a proxy (the node honours HTTPS_PROXY, as Go's client does).
func DownloadHerdr(ctx context.Context, version, src string, w io.Writer, installTimeout time.Duration) error {
	host := src
	if u, err := url.Parse(src); err == nil {
		host = u.Host
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, src, nil)
	if err != nil {
		return fmt.Errorf("没装上 herdr：%w", err)
	}
	resp, err := (&http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{Timeout: 15 * time.Second}).DialContext, TLSHandshakeTimeout: 15 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second}}).Do(req)
	if err == nil && resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return fmt.Errorf("没能下载 herdr %s：%s 回了 HTTP %d", version, host, resp.StatusCode)
	}
	if err == nil {
		defer resp.Body.Close()
		_, err = io.Copy(w, resp.Body)
	}
	if err == nil {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("下载 herdr %s 太慢，%s 内没下完（%s）：网络慢或要走代理，可给这台电脑上的 Persona 设 HTTPS_PROXY 后重启它再试，或手动安装 herdr",
			version, installTimeout, host)
	}
	return fmt.Errorf("没能下载 herdr %s：连不上 %s（%v）。这台电脑可能要走代理：给它上面的 Persona 设 HTTPS_PROXY 后重启它再试，或手动安装 herdr", version, host, err)
}
