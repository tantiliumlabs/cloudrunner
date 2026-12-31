package llm

import (
	"context"
	"errors"
	"fmt"
)

// MediaPDF is the one document type every Claude model reads.
const MediaPDF = "application/pdf"

// MaxDocumentBytes bounds the documents of one request, before encoding.
// Base64 adds a third, and the gateway and Claude both take 32 MB.
const MaxDocumentBytes = 22 << 20

// Document is a file given to the model as it is, layout and pictures
// included. Only Claude models read one: a model that cannot returns
// ErrDocumentUnsupported, and the gateway tries the alias's next model.
//
// Set Ref (a storage key, say) for a document in a run that is checkpointed:
// the checkpoint then keeps the reference and not the bytes, and the client
// loads them again through the loader given to Gateway.WithDocuments.
type Document struct {
	MediaType string `json:"media_type,omitempty"` // default MediaPDF
	Title     string `json:"title,omitempty"`
	Ref       string `json:"ref,omitempty"`
	Data      []byte `json:"data,omitempty"`
}

// DocumentLoader returns the bytes behind a Document's Ref. The context is
// the call's own, so a loader can check whose document it is.
type DocumentLoader func(ctx context.Context, ref string) ([]byte, error)

var (
	// ErrDocumentUnsupported: this model or client cannot read the document.
	ErrDocumentUnsupported = errors.New("llm: document not supported")
	// ErrDocumentTooLarge: the request's documents pass MaxDocumentBytes.
	ErrDocumentTooLarge = errors.New("llm: documents too large for one request")
)

// UserDocument builds a user message holding a document and what to do with
// it. The document comes first, which is how Claude reads one best.
func UserDocument(d Document, text string) Message {
	m := Message{Role: RoleUser, Parts: []Part{{Kind: PartDocument, Document: &d}}}
	if text != "" {
		m.Parts = append(m.Parts, Part{Kind: PartText, Text: text})
	}
	return m
}

// HasDocument reports whether any message carries a document.
func HasDocument(msgs []Message) bool {
	for _, m := range msgs {
		for _, p := range m.Parts {
			if p.Kind == PartDocument {
				return true
			}
		}
	}
	return false
}

// withDocuments returns msgs with every document's bytes in place, loading
// those that only have a Ref. msgs itself is left as it was, so loaded bytes
// never reach a checkpoint.
func withDocuments(ctx context.Context, msgs []Message, load DocumentLoader) ([]Message, error) {
	if !HasDocument(msgs) {
		return msgs, nil
	}
	total := 0
	out := append([]Message(nil), msgs...)
	for i, m := range out {
		if !HasDocument(out[i : i+1]) {
			continue
		}
		parts := append([]Part(nil), m.Parts...)
		for j, p := range parts {
			if p.Kind != PartDocument {
				continue
			}
			if p.Document == nil {
				return nil, fmt.Errorf("%w: empty document part", ErrDocumentUnsupported)
			}
			d := *p.Document
			if d.MediaType == "" {
				d.MediaType = MediaPDF
			}
			if d.MediaType != MediaPDF {
				return nil, fmt.Errorf("%w: %s", ErrDocumentUnsupported, d.MediaType)
			}
			if len(d.Data) == 0 {
				if d.Ref == "" || load == nil {
					return nil, fmt.Errorf("%w: document %q has no data and no loader", ErrDocumentUnsupported, d.Title)
				}
				data, err := load(ctx, d.Ref)
				if err != nil {
					return nil, fmt.Errorf("load document %q: %w", d.Ref, err)
				}
				if len(data) == 0 {
					return nil, fmt.Errorf("%w: document %q is empty", ErrDocumentUnsupported, d.Ref)
				}
				d.Data = data
			}
			if total += len(d.Data); total > MaxDocumentBytes {
				return nil, fmt.Errorf("%w: over %d MB", ErrDocumentTooLarge, MaxDocumentBytes>>20)
			}
			parts[j].Document = &d
		}
		out[i].Parts = parts
	}
	return out, nil
}

// storedParts is parts as a checkpoint keeps them: a document with a Ref
// loses its bytes.
func storedParts(parts []Part) []Part {
	var out []Part
	for i, p := range parts {
		if p.Kind != PartDocument || p.Document == nil || p.Document.Ref == "" || len(p.Document.Data) == 0 {
			continue
		}
		if out == nil {
			out = append([]Part(nil), parts...)
		}
		d := *p.Document
		d.Data = nil
		out[i].Document = &d
	}
	if out == nil {
		return parts
	}
	return out
}
