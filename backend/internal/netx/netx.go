// Package netx has the HTTP client and crash-safe downloads.
package netx

import (
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// Client returns an HTTP client sending the given User-Agent.
func Client(userAgent string, timeout time.Duration) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DialContext = (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	return &http.Client{Timeout: timeout, Transport: uaTransport{ua: userAgent, rt: tr}}
}

type uaTransport struct {
	ua string
	rt http.RoundTripper
}

func (t uaTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Header.Get("User-Agent") == "" {
		r = r.Clone(r.Context())
		r.Header.Set("User-Agent", t.ua)
	}
	return t.rt.RoundTrip(r)
}

// StatusError is returned for HTTP responses outside 2xx.
type StatusError struct {
	URL    string
	Status int
	Body   string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("HTTP %d for %s: %s", e.Status, e.URL, e.Body)
}

// Check turns a non-2xx response into a StatusError (and closes its body).
func Check(resp *http.Response) error {
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	resp.Body.Close()
	return &StatusError{URL: resp.Request.URL.String(), Status: resp.StatusCode, Body: string(b)}
}

// FsyncDir makes a rename in dir durable.
func FsyncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// Download fetches url to dest atomically. Data goes to dest.part and is
// resumed with an HTTP Range request if a previous attempt was interrupted.
// Only a complete (and, if given, checksum-verified) file is renamed into place.
func Download(client *http.Client, url, dest, wantMD5 string) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	part := dest + ".part"
	var offset int64
	if st, err := os.Stat(part); err == nil {
		offset = st.Size()
	}
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return err
	}
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	dl := *client
	dl.Timeout = 0 // large files: rely on the dial timeout and the server
	resp, err := dl.Do(req)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusRequestedRangeNotSatisfiable { // 416: already complete
		if err := Check(resp); err != nil {
			return err
		}
		defer resp.Body.Close()
		flags := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
		if offset > 0 && resp.StatusCode == http.StatusPartialContent {
			flags = os.O_CREATE | os.O_WRONLY | os.O_APPEND
		} else if offset > 0 {
			slog.Info("server ignored range request, restarting", "url", url)
		}
		f, err := os.OpenFile(part, flags, 0o644)
		if err != nil {
			return err
		}
		if _, err := io.Copy(f, resp.Body); err != nil {
			f.Close()
			return err
		}
		if err := f.Sync(); err != nil {
			f.Close()
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
	} else {
		resp.Body.Close()
	}
	if wantMD5 != "" {
		f, err := os.Open(part)
		if err != nil {
			return err
		}
		h := md5.New()
		_, err = io.Copy(h, f)
		f.Close()
		if err != nil {
			return err
		}
		if hex.EncodeToString(h.Sum(nil)) != wantMD5 {
			os.Remove(part)
			return fmt.Errorf("checksum mismatch for %s", url)
		}
	}
	if err := os.Rename(part, dest); err != nil {
		return err
	}
	return FsyncDir(filepath.Dir(dest))
}
