package blobapp

import (
	"context"
	"errors"
	"time"
)

// A read's identity stays unique even if another container opens a
// blob with the same name before the first command returns.
type blobRead struct {
	ctx     context.Context
	cancel  context.CancelFunc
	spinner int
}

func newBlobRead(timeout time.Duration, spinner int) *blobRead {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	return &blobRead{ctx: ctx, cancel: cancel, spinner: spinner}
}

func (m *Model) stopRead(slot **blobRead) {
	r := *slot
	if r == nil {
		return
	}
	*slot = nil
	r.cancel()
	if r.spinner != 0 && m.Loading && m.LoadingSpinnerID == r.spinner {
		m.ClearLoading()
		m.DismissSpinner(r.spinner)
	}
}

func (m *Model) stopPreviewReads() {
	m.stopRead(&m.pendingYank)
	m.stopRead(&m.preview.search.scan)
	m.stopRead(&m.preview.windowRead)
	m.stopRead(&m.preview.formatRead)
	m.stopRead(&m.preview.lineRead)
}

// Request one extra byte so growth since the listing is visible too.
func readWholeBlob(ctx context.Context, reader rangeReader, size int64) ([]byte, error) {
	data, err := reader.ReadBlobRange(ctx, 0, size+1)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != size {
		return nil, errors.New("blob size changed, refresh and retry")
	}
	return data, nil
}
