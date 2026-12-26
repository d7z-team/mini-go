package language

import (
	"errors"
	"maps"
	"strings"
)

var (
	ErrDocumentNotFound = errors.New("document not found")
	ErrVersionRollback  = errors.New("document version must increase")
	ErrFileLimit        = errors.New("workspace file limit reached")
	ErrFileTooLarge     = errors.New("document exceeds file size limit")
)

type Document struct {
	Identity  DocumentIdentity
	Version   int
	Text      string
	Index     LineIndex
	Open      bool
	Suspended bool
}

type DocumentStore struct {
	documents map[DocumentURI]Document
	limits    Limits
}

func NewDocumentStore(limits Limits) *DocumentStore {
	limits = limits.Normalized()
	return &DocumentStore{documents: map[DocumentURI]Document{}, limits: limits}
}

func (s *DocumentStore) Limits() Limits { return s.limits }

func (s *DocumentStore) clone() *DocumentStore {
	return &DocumentStore{documents: maps.Clone(s.documents), limits: s.limits}
}

func (s *DocumentStore) Seed(identity DocumentIdentity, text string) error {
	return s.put(identity, 0, text, false)
}

func (s *DocumentStore) Open(identity DocumentIdentity, version int, text string) error {
	if doc, ok := s.documents[identity.URI]; ok && doc.Open {
		if !doc.Suspended || doc.Identity != identity {
			return errors.New("document is already open")
		}
		if version < doc.Version {
			return ErrVersionRollback
		}
	}
	return s.put(identity, version, text, true)
}

func (s *DocumentStore) Change(uri DocumentURI, version int, changes []ContentChange) error {
	document, ok := s.documents[uri]
	if !ok || !document.Open {
		return ErrDocumentNotFound
	}
	if document.Suspended {
		if len(changes) != 1 || changes[0].Range != nil {
			return ErrInvalidPosition
		}
		return s.Open(document.Identity, version, changes[0].Text)
	}
	if version <= document.Version {
		return ErrVersionRollback
	}
	text := document.Text
	index := document.Index
	for _, change := range changes {
		if change.Range == nil {
			if len(change.Text) > s.limits.MaxFileBytes {
				return ErrFileTooLarge
			}
			text = change.Text
			index = NewLineIndex(text)
			continue
		}
		start, err := index.Offset(change.Range.Start)
		if err != nil {
			return err
		}
		end, err := index.Offset(change.Range.End)
		if err != nil || end < start {
			return ErrInvalidPosition
		}
		if len(change.Text) > s.limits.MaxFileBytes-(len(text)-(end-start)) {
			return ErrFileTooLarge
		}
		text = text[:start] + change.Text + text[end:]
		index = NewLineIndex(text)
	}
	document.Version, document.Text, document.Index, document.Open = version, text, index, true
	s.documents[uri] = document
	return nil
}

func (s *DocumentStore) Close(uri DocumentURI, diskText string) error {
	document, ok := s.documents[uri]
	if !ok || !document.Open {
		return ErrDocumentNotFound
	}
	return s.Seed(document.Identity, diskText)
}

// Suspend invalidates the last accepted text while a full replacement is pending.
func (s *DocumentStore) Suspend(uri DocumentURI, version int) error {
	if d, ok := s.documents[uri]; ok {
		if d.Open && version < d.Version {
			return ErrVersionRollback
		}
		s.documents[uri] = Document{Identity: d.Identity, Open: true, Version: version, Suspended: true}
	}
	return nil
}

func (s *DocumentStore) Delete(uri DocumentURI) error {
	if d, ok := s.documents[uri]; !ok || !d.Open {
		return ErrDocumentNotFound
	}
	delete(s.documents, uri)
	return nil
}

func (s *DocumentStore) Document(uri DocumentURI) (Document, bool) {
	document, ok := s.documents[uri]
	return document, ok
}

func (s *DocumentStore) Documents() []Document {
	out := make([]Document, 0, len(s.documents))
	for _, document := range s.documents {
		out = append(out, document)
	}
	return out
}

func (s *DocumentStore) put(identity DocumentIdentity, version int, text string, open bool) error {
	if strings.TrimSpace(string(identity.URI)) == "" || strings.TrimSpace(identity.ModulePath) == "" || strings.TrimSpace(identity.Path) == "" {
		return errors.New("document identity is incomplete")
	}
	if s.limits.MaxFiles > 0 {
		if _, exists := s.documents[identity.URI]; !exists && len(s.documents) >= s.limits.MaxFiles {
			return ErrFileLimit
		}
	}
	if s.limits.MaxFileBytes > 0 && len(text) > s.limits.MaxFileBytes {
		return ErrFileTooLarge
	}
	s.documents[identity.URI] = Document{Identity: identity, Version: version, Text: text, Index: NewLineIndex(text), Open: open}
	return nil
}
