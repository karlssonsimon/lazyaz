package blobapp

import "testing"

func TestLocalCopySupersedesPendingYank(t *testing.T) {
	d := openTestPreview(t, "data.txt", []byte("abcdef"))
	d.m.preview.windowData = d.m.preview.windowData[:2]
	d.m, _ = d.m.yankByteRange(0, 5)
	read := d.m.pendingYank
	if read == nil {
		t.Fatal("expected a streamed yank")
	}
	d.m, _ = d.m.copyText("new")
	if read.ctx.Err() == nil || d.m.Loading {
		t.Fatal("local copy did not cancel the download")
	}
	_, cmd := d.m.handleYankDone(yankDoneMsg{read: read, text: "older"})
	if cmd != nil {
		t.Fatal("late result scheduled a clipboard write")
	}
}

func TestIncompleteYankLeavesClipboardAndOtherSpinnerAlone(t *testing.T) {
	d := openTestPreview(t, "data.txt", []byte("ab"))
	d.m, _ = d.m.yankByteRange(0, 5)
	read := d.m.pendingYank
	if read == nil {
		t.Fatal("expected a streamed yank")
	}
	d.m.StartLoading(blobsPane, "Listing")
	msg := yankRangeCmd(read, d.blob, 0, 5)().(yankDoneMsg)
	m, cmd := d.m.handleYankDone(msg)
	if msg.err == nil || cmd != nil || m.pendingYank != nil {
		t.Fatal("incomplete yank should fail without a clipboard write")
	}
	if !m.Loading || m.LoadingPane != blobsPane {
		t.Fatal("yank cleared another spinner")
	}
}
