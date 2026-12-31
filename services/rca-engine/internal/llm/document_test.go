package llm

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"testing"
)

func okTurn(w http.ResponseWriter, _ int) {
	streamEvents(w, "anthropic/claude-opus-5-5",
		`{"type":"message_start","message":{"usage":{"input_tokens":9}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`,
		`{"type":"message_stop"}`)
}

func sentDocument(t *testing.T, f *fakeGateway, call int) map[string]any {
	t.Helper()
	msg := f.calls[call].body["messages"].([]any)[0].(map[string]any)
	return msg["content"].([]any)[0].(map[string]any)
}

func TestGatewaySendsDocument(t *testing.T) {
	f := newFakeGateway(t, okTurn)
	g := NewGateway(GatewayConfig{URL: f.srv.URL, Token: "t"})
	pdf := []byte("%PDF-1.7 deck")
	_, err := g.Generate(context.Background(), &Request{Tier: TierDeep,
		Messages: []Message{UserDocument(Document{Title: "Deck", Data: pdf}, "Critique this deck")}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	blk := sentDocument(t, f, 0)
	src := blk["source"].(map[string]any)
	if blk["type"] != "document" || blk["title"] != "Deck" || src["type"] != "base64" || src["media_type"] != MediaPDF ||
		src["data"] != base64.StdEncoding.EncodeToString(pdf) {
		t.Fatalf("document block %v", blk)
	}
}

func TestDocumentByReferenceSurvivesCheckpointAndReloads(t *testing.T) {
	f := newFakeGateway(t, okTurn)
	pdf := []byte("%PDF-1.7 the bytes that must not be stored")
	loads := 0
	g := NewGateway(GatewayConfig{URL: f.srv.URL, Token: "t"}).WithDocuments(func(_ context.Context, ref string) ([]byte, error) {
		loads++
		if ref != "ws1/deck" {
			t.Errorf("ref %q", ref)
		}
		return pdf, nil
	})
	msgs := []Message{UserDocument(Document{Ref: "ws1/deck", Data: pdf}, "Critique")}
	stored, err := EncodeMessages(msgs)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(stored, []byte(base64.StdEncoding.EncodeToString(pdf))) {
		t.Fatal("checkpoint holds the document's bytes")
	}
	if len(msgs[0].Parts[0].Document.Data) == 0 {
		t.Fatal("encoding emptied the caller's document")
	}
	resumed, err := DecodeMessages(stored)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.Generate(context.Background(), &Request{Messages: resumed}, nil); err != nil {
		t.Fatal(err)
	}
	if loads != 1 || sentDocument(t, f, 0)["source"].(map[string]any)["data"] != base64.StdEncoding.EncodeToString(pdf) {
		t.Fatalf("loads %d, block %v", loads, sentDocument(t, f, 0))
	}
	if len(resumed[0].Parts[0].Document.Data) != 0 {
		t.Fatal("loaded bytes leaked into the conversation")
	}
}

func TestDocumentWithoutReferenceKeepsItsBytes(t *testing.T) {
	stored, err := EncodeMessages([]Message{UserDocument(Document{Data: []byte("abc")}, "")})
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeMessages(stored)
	if err != nil {
		t.Fatal(err)
	}
	if string(got[0].Parts[0].Document.Data) != "abc" {
		t.Fatalf("lost the only copy: %+v", got[0].Parts[0].Document)
	}
}

func TestBadDocumentsNeverReachTheGateway(t *testing.T) {
	f := newFakeGateway(t, okTurn)
	boom := errors.New("storage down")
	big := bytes.Repeat([]byte("x"), MaxDocumentBytes/2+1)
	for name, c := range map[string]struct {
		msgs []Message
		load DocumentLoader
		want error
	}{
		"other type":     {msgs: []Message{UserDocument(Document{MediaType: "application/zip", Data: []byte("x")}, "")}, want: ErrDocumentUnsupported},
		"no loader":      {msgs: []Message{UserDocument(Document{Ref: "a"}, "")}, want: ErrDocumentUnsupported},
		"empty":          {msgs: []Message{UserDocument(Document{Ref: "a"}, "")}, load: func(context.Context, string) ([]byte, error) { return nil, nil }, want: ErrDocumentUnsupported},
		"loader fails":   {msgs: []Message{UserDocument(Document{Ref: "a"}, "")}, load: func(context.Context, string) ([]byte, error) { return nil, boom }, want: boom},
		"nil document":   {msgs: []Message{{Role: RoleUser, Parts: []Part{{Kind: PartDocument}}}}, want: ErrDocumentUnsupported},
		"too big in all": {msgs: []Message{UserDocument(Document{Data: big}, ""), UserDocument(Document{Data: big}, "")}, want: ErrDocumentTooLarge},
	} {
		g := NewGateway(GatewayConfig{URL: f.srv.URL, Token: "t"}).WithDocuments(c.load)
		if _, err := g.Generate(context.Background(), &Request{Messages: c.msgs}, nil); !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", name, err, c.want)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("%d calls reached the gateway", len(f.calls))
	}
}
