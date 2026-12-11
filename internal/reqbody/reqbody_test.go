package reqbody

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func gz(t *testing.T, plain []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write(plain); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// read opens a posted body and reads all of it.
func read(t *testing.T, body []byte, encoding string, wire, size int64) ([]byte, error) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body))
	if encoding != "" {
		req.Header.Set("Content-Encoding", encoding)
	}
	rc, err := Open(httptest.NewRecorder(), req, wire, size)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

func TestOpenReadsPlainAndGzippedAlike(t *testing.T) {
	doc := []byte(`{"report":{"target":"octocat"}}`)
	cases := []struct {
		name, encoding string
		body           []byte
	}{
		{"plain", "", doc},
		{"gzipped and labelled", "gzip", gz(t, doc)},
		// The two cases a proxy can create by touching one half of the pair.
		{"gzipped, header stripped on the way", "", gz(t, doc)},
		{"labelled gzip, already inflated on the way", "gzip", doc},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := read(t, c.body, c.encoding, 1<<20, 1<<20)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, doc) {
				t.Errorf("got %q, want %q", got, doc)
			}
		})
	}
}

// TestOpenRefusesADecompressionBomb is the reason there are two limits. A
// megabyte of zeros is about a kilobyte of gzip, far under any limit on the
// wire, and without a limit on the inflated size it would be read whole.
func TestOpenRefusesADecompressionBomb(t *testing.T) {
	bomb := gz(t, make([]byte, 1<<20))
	if len(bomb) > 4096 {
		t.Fatalf("the fixture should be tiny on the wire, it is %d bytes", len(bomb))
	}
	got, err := read(t, bomb, "gzip", 1<<20, 64<<10)
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("want ErrTooLarge, got %v after %d bytes", err, len(got))
	}
	if len(got) > 64<<10 {
		t.Errorf("%d bytes were handed out past a %d byte limit", len(got), 64<<10)
	}
	if !TooLarge(err) {
		t.Error("TooLarge does not recognise the error")
	}
}

func TestSizeLimitIsExact(t *testing.T) {
	doc := []byte(strings.Repeat("a", 1000))
	for _, body := range [][]byte{doc, gz(t, doc)} {
		if got, err := read(t, body, "", 1<<20, 1000); err != nil || len(got) != 1000 {
			t.Errorf("a body of exactly the limit must pass: %d bytes, %v", len(got), err)
		}
		if _, err := read(t, body, "", 1<<20, 999); !errors.Is(err, ErrTooLarge) {
			t.Errorf("a body one byte over the limit must fail with ErrTooLarge, got %v", err)
		}
	}
}

func TestWireLimitAppliesToWhatIsSent(t *testing.T) {
	_, err := read(t, []byte(strings.Repeat("a", 5000)), "", 1000, 1<<20)
	if err == nil {
		t.Fatal("a body over the wire limit was read whole")
	}
	if !TooLarge(err) {
		t.Errorf("TooLarge does not recognise the wire limit error: %v", err)
	}
}

func TestEmptyBodyIsEmptyNotAnError(t *testing.T) {
	got, err := read(t, nil, "", 1<<20, 1<<20)
	if err != nil || len(got) != 0 {
		t.Errorf("an empty body should read as nothing: %d bytes, %v", len(got), err)
	}
	// One byte is too short to tell what it is, and must still be handed over.
	got, err = read(t, []byte("{"), "", 1<<20, 1<<20)
	if err != nil || string(got) != "{" {
		t.Errorf("a one byte body should be handed over as it is: %q, %v", got, err)
	}
}

func TestDamagedGzipIsAnError(t *testing.T) {
	whole := gz(t, []byte(strings.Repeat(`{"a":1}`, 200)))
	if _, err := read(t, whole[:len(whole)/2], "gzip", 1<<20, 1<<20); err == nil {
		t.Error("half a gzip stream was accepted as a whole body")
	}
	// The right two bytes and then nothing a gzip reader can open.
	if _, err := read(t, []byte{0x1f, 0x8b, 0xff, 0xff}, "gzip", 1<<20, 1<<20); err == nil {
		t.Error("a broken gzip header was accepted")
	}
	if TooLarge(errors.New("some other failure")) {
		t.Error("TooLarge claims an unrelated error")
	}
}
