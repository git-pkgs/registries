package repoindex

import (
	"encoding/xml"
	"fmt"
	"strings"
)

// Repomd is an RPM repository's repodata/repomd.xml.
type Repomd struct {
	// Data lists every data entry in file order: primary, filelists,
	// other, updateinfo and any others the repository publishes.
	Data []RepomdData
}

// RepomdData is one data entry of repomd.xml.
type RepomdData struct {
	Type string
	// Href is the location as written, relative to the repository root.
	// It is not checked: a caller that fetches it should confirm it stays
	// inside the repository.
	Href string
	// ChecksumType is the checksum algorithm in lower case, such as sha256,
	// or "" when the entry lists no checksum.
	ChecksumType string
	Checksum     string // lower case hex
	Size         int64  // 0 when the entry lists no size
}

// ParseRepomd reads a repomd.xml document.
func ParseRepomd(data []byte) (*Repomd, error) {
	var doc struct {
		Data []struct {
			Type     string `xml:"type,attr"`
			Checksum struct {
				Type  string `xml:"type,attr"`
				Value string `xml:",chardata"`
			} `xml:"checksum"`
			Location struct {
				Href string `xml:"href,attr"`
			} `xml:"location"`
			Size int64 `xml:"size"`
		} `xml:"data"`
	}
	if err := xml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("%w: repomd.xml: %w", ErrMalformed, err)
	}
	m := &Repomd{Data: make([]RepomdData, 0, len(doc.Data))}
	for _, d := range doc.Data {
		m.Data = append(m.Data, RepomdData{
			Type:         d.Type,
			Href:         d.Location.Href,
			ChecksumType: strings.ToLower(strings.TrimSpace(d.Checksum.Type)),
			Checksum:     strings.ToLower(strings.TrimSpace(d.Checksum.Value)),
			Size:         d.Size,
		})
	}
	return m, nil
}

// ByType returns the first entry of the given type, such as primary.
func (m *Repomd) ByType(dataType string) (RepomdData, bool) {
	for _, d := range m.Data {
		if d.Type == dataType {
			return d, true
		}
	}
	return RepomdData{}, false
}

// ByHref returns the first entry whose location is href.
func (m *Repomd) ByHref(href string) (RepomdData, bool) {
	for _, d := range m.Data {
		if d.Href == href {
			return d, true
		}
	}
	return RepomdData{}, false
}
