package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
)

const defaultUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36 HyperIDM/1.0"

func applyRequestHeaders(req *http.Request, headers map[string]string, cookies, referer, userAgent, username, password string, fallbackUA string) {
	ua := strings.TrimSpace(userAgent)
	if ua == "" {
		ua = strings.TrimSpace(fallbackUA)
	}
	if ua == "" {
		ua = defaultUserAgent
	}
	req.Header.Set("User-Agent", ua)

	for k, v := range headers {
		if strings.TrimSpace(k) != "" {
			req.Header.Set(k, v)
		}
	}
	if strings.TrimSpace(referer) != "" {
		req.Header.Set("Referer", referer)
	}
	if strings.TrimSpace(cookies) != "" {
		req.Header.Set("Cookie", cookies)
	}
	if username != "" || password != "" {
		req.SetBasicAuth(username, password)
	}
}

// ProbeURL inspects a remote HTTP/HTTPS URL to extract filename, total size, and range support.
func ProbeURL(ctx context.Context, req ProbeRequest, client *http.Client, settings Settings) (*ProbeResult, error) {
	parsed, err := url.Parse(strings.TrimSpace(req.URL))
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, errors.New("invalid HTTP/HTTPS URL")
	}

	// Primary probe: GET with Range: bytes=0-0 (more reliable than HEAD on modern CDNs)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return nil, err
	}
	applyRequestHeaders(httpReq, req.Headers, req.Cookies, req.Referer, req.UserAgent, req.Username, req.Password, settings.DefaultUserAgent)
	httpReq.Header.Set("Range", "bytes=0-0")

	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("probe request failed: %w", err)
	}

	finalURL := parsed.String()
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}

	statusCode := resp.StatusCode
	contentType := resp.Header.Get("Content-Type")
	cd := resp.Header.Get("Content-Disposition")
	acceptRanges := false
	totalSize := int64(-1)

	switch statusCode {
	case http.StatusPartialContent:
		acceptRanges = true
		if cr := resp.Header.Get("Content-Range"); cr != "" {
			totalSize = parseTotalFromContentRange(cr)
		}
		if totalSize < 0 && resp.ContentLength > 1 {
			totalSize = resp.ContentLength
		}
		_, _ = io.CopyN(io.Discard, resp.Body, 4)
		_ = resp.Body.Close()

	case http.StatusOK:
		acceptRanges = false
		totalSize = resp.ContentLength
		_ = resp.Body.Close()

	default:
		// Check 416 Content-Range: bytes */0 for empty file, or fallback to HEAD
		if statusCode == http.StatusRequestedRangeNotSatisfiable {
			if cr := resp.Header.Get("Content-Range"); strings.HasSuffix(strings.TrimSpace(cr), "/0") {
				_ = resp.Body.Close()
				totalSize = 0
				acceptRanges = true
				break
			}
		}
		_ = resp.Body.Close()

		headReq, headErr := http.NewRequestWithContext(ctx, http.MethodHead, parsed.String(), nil)
		if headErr != nil {
			return nil, fmt.Errorf("HTTP %d %s", statusCode, http.StatusText(statusCode))
		}
		applyRequestHeaders(headReq, req.Headers, req.Cookies, req.Referer, req.UserAgent, req.Username, req.Password, settings.DefaultUserAgent)
		headResp, headErr := client.Do(headReq)
		if headErr != nil {
			return nil, fmt.Errorf("HTTP %d %s", statusCode, http.StatusText(statusCode))
		}
		defer headResp.Body.Close()

		if headResp.StatusCode >= 400 {
			return nil, fmt.Errorf("HTTP %d %s", headResp.StatusCode, http.StatusText(headResp.StatusCode))
		}
		statusCode = headResp.StatusCode
		if headResp.Request != nil && headResp.Request.URL != nil {
			finalURL = headResp.Request.URL.String()
		}
		if headResp.Header.Get("Content-Type") != "" {
			contentType = headResp.Header.Get("Content-Type")
		}
		if headResp.Header.Get("Content-Disposition") != "" {
			cd = headResp.Header.Get("Content-Disposition")
		}
		totalSize = headResp.ContentLength
		acceptRanges = strings.Contains(strings.ToLower(headResp.Header.Get("Accept-Ranges")), "bytes") && totalSize > 0
	}

	fileName := extractFilename(cd, finalURL, contentType)
	cat := DetectCategory(fileName, settings.Categories)
	saveDir := ResolveSaveDir(settings.BaseDownloadDir, cat)
	proto := ClassifyURLProtocol(finalURL, contentType)
	isWebPage := strings.Contains(strings.ToLower(contentType), "text/html")

	return &ProbeResult{
		URL:          parsed.String(),
		FinalURL:     finalURL,
		FileName:     fileName,
		TotalSize:    totalSize,
		AcceptRanges: acceptRanges,
		ContentType:  contentType,
		Category:     cat.Name,
		SaveDir:      saveDir,
		StatusCode:   statusCode,
		IsStream:     proto != "http",
		IsWebPage:    isWebPage,
		Protocol:     proto,
	}, nil
}

func parseTotalFromContentRange(cr string) int64 {
	// Formats: "bytes 0-0/12345" or "bytes 0-0/*"
	idx := strings.LastIndex(cr, "/")
	if idx < 0 || idx+1 >= len(cr) {
		return -1
	}
	tail := strings.TrimSpace(cr[idx+1:])
	if tail == "*" {
		return -1
	}
	v, err := strconv.ParseInt(tail, 10, 64)
	if err != nil {
		return -1
	}
	return v
}

func extractFilename(contentDisposition, rawURL, contentType string) string {
	if contentDisposition != "" {
		_, params, err := mime.ParseMediaType(contentDisposition)
		if err == nil {
			if fn := strings.TrimSpace(params["filename"]); fn != "" {
				return SanitizeWindowsFilename(fn)
			}
		}
		// Fallback for unquoted Content-Disposition filename=...
		lower := strings.ToLower(contentDisposition)
		if idx := strings.Index(lower, "filename="); idx >= 0 {
			rest := strings.TrimSpace(contentDisposition[idx+len("filename="):])
			if semi := strings.Index(rest, ";"); semi >= 0 {
				rest = rest[:semi]
			}
			rest = strings.Trim(rest, "\"' ")
			if rest != "" {
				return SanitizeWindowsFilename(rest)
			}
		}
	}

	if u, err := url.Parse(rawURL); err == nil {
		if base := path.Base(u.Path); base != "" && base != "/" && base != "." {
			if unescaped, err := url.PathUnescape(base); err == nil && unescaped != "" {
				base = unescaped
			}
			// Ensure we keep meaningful names
			if base != "" {
				return SanitizeWindowsFilename(base)
			}
		}
		q := u.Query()
		for _, key := range []string{"filename", "file", "name", "download", "f"} {
			if v := strings.TrimSpace(q.Get(key)); v != "" {
				return SanitizeWindowsFilename(v)
			}
		}
	}

	if contentType != "" {
		mediaType, _, err := mime.ParseMediaType(contentType)
		if err == nil {
			if exts, err := mime.ExtensionsByType(mediaType); err == nil && len(exts) > 0 {
				return SanitizeWindowsFilename("download" + exts[0])
			}
		}
	}

	return "download.bin"
}
