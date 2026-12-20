package utils

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"
)

// The limits of DownloadFile, variables so a test can shorten them.
var (
	downloadConnect = DefaultConnectTimeout
	downloadIdle    = DefaultIdleTimeout
)

// downloadProxy picks the proxy of a request, from the environment. A variable so a test can name one.
var downloadProxy = http.ProxyFromEnvironment

// downloadHeaderTimeout is how long a server may take to answer before it sends anything.
const downloadHeaderTimeout = time.Minute

// DownloadFile downloads a file from url to destPath.
//   - The download is cancelled if ctx is cancelled.
//   - There is no limit on its total time. It fails when no connection is made in downloadConnect, or the server sends no data for downloadIdle.
func DownloadFile(ctx context.Context, url, destPath string) error {
	ctx, g := NewGuard(ctx, downloadConnect, downloadIdle)
	defer g.Stop()

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = downloadProxy
	transport.ResponseHeaderTimeout = downloadHeaderTimeout
	client := &http.Client{Transport: transport}
	defer transport.CloseIdleConnections()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("failed to create request for %s: %w", url, err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to fetch %s: %w", url, g.Err(err))
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("failed to download: HTTP %d", resp.StatusCode)
	}

	tmpPath := destPath + ".tmp"
	file, err := CreateFileWritable(tmpPath)
	if err != nil {
		return fmt.Errorf("failed to create file: %w", err)
	}

	// A shared filesystem reports a failed write at close, so its error counts.
	_, err = io.Copy(file, g.Body(resp.Body))
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("failed to write file: %w", g.Err(err))
	}

	if err := os.Rename(tmpPath, destPath); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("failed to rename file: %w", err)
	}

	ShareWithParentGroup(destPath)

	return nil
}

// DownloadExecutable downloads a file and sets it as executable (PermExec).
// The download is cancelled if ctx is cancelled.
func DownloadExecutable(ctx context.Context, url, destPath string) error {
	if err := DownloadFile(ctx, url, destPath); err != nil {
		return err
	}

	if err := MakeExecutable(destPath); err != nil {
		return fmt.Errorf("failed to set executable permissions: %w", err)
	}

	return nil
}
