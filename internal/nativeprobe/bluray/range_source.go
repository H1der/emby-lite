package bluray

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

const (
	defaultISOBlockSize  = 256 << 10 // 256KB per Range fetch
	defaultISOMaxBlocks  = 64        // up to 16MB cached in memory
	defaultISOMaxBudget  = 32 << 20  // hard cap 32MB total fetched over HTTP for ISO probing
)

// HTTPRangeReaderAt implements io.ReaderAt over an HTTP/HTTPS URL using cached bounded Range requests.
// It is designed for random-access UDF + MPLS + M2TS prefix extraction without downloading full ISOs.
type HTTPRangeReaderAt struct {
	ctx       context.Context
	client    *http.Client
	url       string
	userAgent string
	blockSize int64
	maxBudget int64
	size      int64

	mu      sync.Mutex
	fetched int64
	blocks  map[int64][]byte
	order   []int64
}

// NewHTTPRangeReaderAt opens a remote HTTP/HTTPS ISO for bounded random access and discovers its total size.
func NewHTTPRangeReaderAt(ctx context.Context, client *http.Client, targetURL, userAgent string) (*HTTPRangeReaderAt, error) {
	if client == nil {
		client = http.DefaultClient
	}
	ua := strings.TrimSpace(userAgent)
	if ua == "" {
		ua = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	}
	r := &HTTPRangeReaderAt{
		ctx:       ctx,
		client:    client,
		url:       targetURL,
		userAgent: ua,
		blockSize: defaultISOBlockSize,
		maxBudget: defaultISOMaxBudget,
		blocks:    make(map[int64][]byte, 16),
	}
	// Fetch block 0 to discover total size via Content-Range.
	if _, err := r.getBlock(0); err != nil {
		return nil, err
	}
	if r.size <= 0 {
		return nil, errors.New("unable to determine remote ISO size")
	}
	return r, nil
}

func (r *HTTPRangeReaderAt) Size() int64 { return r.size }

func (r *HTTPRangeReaderAt) BytesFetched() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fetched
}

func (r *HTTPRangeReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("negative offset")
	}
	if len(p) == 0 {
		return 0, nil
	}
	if r.size > 0 && off >= r.size {
		return 0, io.EOF
	}

	total := 0
	for total < len(p) {
		curOff := off + int64(total)
		if r.size > 0 && curOff >= r.size {
			return total, io.EOF
		}
		blockIdx := curOff / r.blockSize
		blk, err := r.getBlock(blockIdx)
		if err != nil {
			return total, err
		}
		rel := int(curOff - blockIdx*r.blockSize)
		if rel >= len(blk) {
			return total, io.EOF
		}
		n := copy(p[total:], blk[rel:])
		total += n
	}
	return total, nil
}

func (r *HTTPRangeReaderAt) getBlock(blockIdx int64) ([]byte, error) {
	r.mu.Lock()
	if blk, ok := r.blocks[blockIdx]; ok {
		r.mu.Unlock()
		return blk, nil
	}
	if r.fetched >= r.maxBudget {
		r.mu.Unlock()
		return nil, errors.New("remote ISO probe byte budget exceeded")
	}
	r.mu.Unlock()

	start := blockIdx * r.blockSize
	end := start + r.blockSize - 1
	if r.size > 0 && end >= r.size {
		end = r.size - 1
	}
	if r.size > 0 && start > end {
		return nil, io.EOF
	}

	req, err := http.NewRequestWithContext(r.ctx, http.MethodGet, r.url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
	req.Header.Set("User-Agent", r.userAgent)

	resp, err := r.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("remote ISO HTTP %d", resp.StatusCode)
	}

	if cr := resp.Header.Get("Content-Range"); cr != "" {
		if idx := strings.LastIndex(cr, "/"); idx > 0 {
			if sz, parseErr := strconv.ParseInt(strings.TrimSpace(cr[idx+1:]), 10, 64); parseErr == nil && sz > 0 {
				r.size = sz
			}
		}
	} else if resp.StatusCode == http.StatusOK && resp.ContentLength > 0 && start == 0 {
		r.size = resp.ContentLength
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, r.blockSize))
	if err != nil {
		return nil, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	r.fetched += int64(len(data))
	if _, exists := r.blocks[blockIdx]; !exists {
		if len(r.order) >= defaultISOMaxBlocks {
			evict := r.order[0]
			r.order = r.order[1:]
			delete(r.blocks, evict)
		}
		r.blocks[blockIdx] = data
		r.order = append(r.order, blockIdx)
	}
	return data, nil
}
