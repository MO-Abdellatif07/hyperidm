package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/html"
)

const maxBatchURLs = 500

var (
	numBracketRe  = regexp.MustCompile(`\[(\d+)-(\d+)\]`)
	charBracketRe = regexp.MustCompile(`\[([a-zA-Z])-([a-zA-Z])\]`)
)

// ExpandBatchPattern expands wildcard URLs:
// 1. Numeric bracket ranges like file_[01-20].zip
// 2. Single-letter bracket ranges like part_[a-e].rar
// 3. IDM '*' wildcard replaced with from..to zero-padded to padWidth
func ExpandBatchPattern(pattern string, from, to, padWidth int) ([]string, error) {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return nil, errors.New("pattern cannot be empty")
	}

	if m := numBracketRe.FindStringSubmatchIndex(pattern); m != nil {
		startStr := pattern[m[2]:m[3]]
		endStr := pattern[m[4]:m[5]]
		startVal, err1 := strconv.Atoi(startStr)
		endVal, err2 := strconv.Atoi(endStr)
		if err1 != nil || err2 != nil {
			return nil, errors.New("invalid numeric range in pattern")
		}
		if startVal > endVal {
			return nil, errors.New("range start must be <= range end")
		}
		count := endVal - startVal + 1
		if count > maxBatchURLs {
			return nil, fmt.Errorf("expanded batch exceeds maximum limit of %d URLs", maxBatchURLs)
		}
		width := len(startStr)
		if len(endStr) > width && !strings.HasPrefix(startStr, "0") {
			width = 0
		}
		prefix := pattern[:m[0]]
		suffix := pattern[m[1]:]
		out := make([]string, 0, count)
		for i := startVal; i <= endVal; i++ {
			var token string
			if width > 0 && strings.HasPrefix(startStr, "0") {
				token = fmt.Sprintf("%0*d", width, i)
			} else if width > 1 && len(startStr) == len(endStr) {
				token = fmt.Sprintf("%0*d", width, i)
			} else {
				token = strconv.Itoa(i)
			}
			out = append(out, prefix+token+suffix)
		}
		return out, nil
	}

	if m := charBracketRe.FindStringSubmatchIndex(pattern); m != nil {
		startCh := pattern[m[2]]
		endCh := pattern[m[4]]
		if startCh > endCh {
			return nil, errors.New("character range start must be <= end")
		}
		count := int(endCh - startCh + 1)
		if count > maxBatchURLs {
			return nil, fmt.Errorf("expanded batch exceeds maximum limit of %d URLs", maxBatchURLs)
		}
		prefix := pattern[:m[0]]
		suffix := pattern[m[1]:]
		out := make([]string, 0, count)
		for ch := startCh; ch <= endCh; ch++ {
			out = append(out, prefix+string(ch)+suffix)
		}
		return out, nil
	}

	if strings.Contains(pattern, "*") {
		if from > to {
			return nil, errors.New("'from' must be <= 'to'")
		}
		count := to - from + 1
		if count > maxBatchURLs {
			return nil, fmt.Errorf("expanded batch exceeds maximum limit of %d URLs", maxBatchURLs)
		}
		if padWidth < 0 {
			padWidth = 0
		}
		out := make([]string, 0, count)
		for i := from; i <= to; i++ {
			var token string
			if padWidth > 0 {
				token = fmt.Sprintf("%0*d", padWidth, i)
			} else {
				token = strconv.Itoa(i)
			}
			out = append(out, strings.Replace(pattern, "*", token, 1))
		}
		return out, nil
	}

	return []string{pattern}, nil
}

// GrabOptions configures Site Grabber link discovery.
type GrabOptions struct {
	ProbeSizes bool   `json:"probeSizes"`
	Cookies    string `json:"cookies,omitempty"`
	Referer    string `json:"referer,omitempty"`
	UserAgent  string `json:"userAgent,omitempty"`
}

// GrabItem represents one discovered downloadable resource on a page.
type GrabItem struct {
	URL       string `json:"url"`
	FileName  string `json:"fileName"`
	Category  string `json:"category"` // Video, Music, Compressed, Documents, Programs, Images, Other
	Extension string `json:"extension"`
	Size      int64  `json:"size"` // -1 if unknown
	Tag       string `json:"tag"`
}

// GrabResult contains all extracted links from a webpage.
type GrabResult struct {
	PageURL string     `json:"pageUrl"`
	Title   string     `json:"title"`
	Items   []GrabItem `json:"items"`
}

var imageExts = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true, ".svg": true, ".bmp": true, ".ico": true, ".avif": true,
}

// GrabSite crawls a webpage and extracts categorized downloadable files and media links.
func GrabSite(ctx context.Context, pageURL string, opts GrabOptions, client *http.Client, settings Settings) (*GrabResult, error) {
	baseURL, err := url.Parse(strings.TrimSpace(pageURL))
	if err != nil || (baseURL.Scheme != "http" && baseURL.Scheme != "https") || baseURL.Host == "" {
		return nil, errors.New("invalid HTTP/HTTPS webpage URL")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL.String(), nil)
	if err != nil {
		return nil, err
	}
	applyRequestHeaders(req, nil, opts.Cookies, opts.Referer, opts.UserAgent, "", "", settings.DefaultUserAgent)

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch page: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("HTTP %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	}
	if resp.Request != nil && resp.Request.URL != nil {
		baseURL = resp.Request.URL
	}

	limited := io.LimitReader(resp.Body, 5*1024*1024)
	doc, err := html.Parse(limited)
	if err != nil {
		return nil, fmt.Errorf("HTML parse failed: %w", err)
	}

	seen := make(map[string]bool)
	var items []GrabItem
	var pageTitle string

	addCandidate := func(rawRef, tagName string) {
		rawRef = strings.TrimSpace(rawRef)
		if rawRef == "" || strings.HasPrefix(rawRef, "#") ||
			strings.HasPrefix(strings.ToLower(rawRef), "javascript:") ||
			strings.HasPrefix(strings.ToLower(rawRef), "mailto:") ||
			strings.HasPrefix(strings.ToLower(rawRef), "data:") ||
			strings.HasPrefix(strings.ToLower(rawRef), "blob:") {
			return
		}
		refURL, err := baseURL.Parse(rawRef)
		if err != nil || (refURL.Scheme != "http" && refURL.Scheme != "https") {
			return
		}
		refURL.Fragment = ""
		abs := refURL.String()
		if seen[abs] {
			return
		}
		seen[abs] = true

		fileName := extractFilename("", abs, "")
		ext := strings.ToLower(path.Ext(refURL.Path))
		if ext == "" {
			ext = strings.ToLower(path.Ext(fileName))
		}

		// Filter out noisy webpage links unless they are direct media tags or have recognizable extensions
		catName := classifyGrabCategory(ext, tagName, settings.Categories)
		if catName == "Skip" {
			return
		}

		items = append(items, GrabItem{
			URL:       abs,
			FileName:  fileName,
			Category:  catName,
			Extension: strings.TrimPrefix(ext, "."),
			Size:      -1,
			Tag:       tagName,
		})
	}

	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			switch n.Data {
			case "title":
				if n.FirstChild != nil && n.FirstChild.Type == html.TextNode && pageTitle == "" {
					pageTitle = strings.TrimSpace(n.FirstChild.Data)
				}
			case "a":
				for _, a := range n.Attr {
					if a.Key == "href" {
						addCandidate(a.Val, "a")
					}
				}
			case "video", "audio", "source":
				for _, a := range n.Attr {
					if a.Key == "src" || a.Key == "data-src" {
						addCandidate(a.Val, n.Data)
					}
				}
			case "img":
				for _, a := range n.Attr {
					if a.Key == "src" || a.Key == "data-src" {
						addCandidate(a.Val, "img")
					}
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)

	if opts.ProbeSizes && len(items) > 0 {
		limit := len(items)
		if limit > 60 {
			limit = 60
		}
		sem := make(chan struct{}, 6)
		var wg sync.WaitGroup
		for i := 0; i < limit; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()

				pCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
				defer cancel()
				res, err := ProbeURL(pCtx, ProbeRequest{
					URL:       items[idx].URL,
					Cookies:   opts.Cookies,
					Referer:   baseURL.String(),
					UserAgent: opts.UserAgent,
				}, client, settings)
				if err == nil && res.TotalSize >= 0 {
					items[idx].Size = res.TotalSize
					if res.FileName != "" && res.FileName != "download.bin" {
						items[idx].FileName = res.FileName
					}
				}
			}(i)
		}
		wg.Wait()
	}

	return &GrabResult{
		PageURL: baseURL.String(),
		Title:   pageTitle,
		Items:   items,
	}, nil
}

func classifyGrabCategory(ext, tag string, rules []CategoryRule) string {
	if imageExts[ext] || tag == "img" {
		if ext == "" || ext == ".html" || ext == ".htm" || ext == ".php" {
			if tag != "img" {
				return "Skip"
			}
		}
		return "Images"
	}
	if tag == "video" || tag == "source" {
		if ext == "" || ext == ".mp4" || ext == ".mkv" || ext == ".webm" || ext == ".m3u8" || ext == ".mov" || ext == ".avi" {
			return "Video"
		}
	}
	if tag == "audio" {
		return "Music"
	}
	if ext == "" || ext == ".html" || ext == ".htm" || ext == ".php" || ext == ".asp" || ext == ".aspx" || ext == ".jsp" || ext == ".css" {
		return "Skip"
	}

	cat := DetectCategory("file"+ext, rules)
	if cat.Name != "General" {
		return cat.Name
	}
	// Accept common miscellaneous downloadable binary/data extensions
	switch ext {
	case ".bin", ".img", ".dmg", ".torrent", ".json", ".xml", ".yaml", ".yml", ".sql", ".wasm", ".jar", ".whl":
		return "Other"
	default:
		return "Other"
	}
}
