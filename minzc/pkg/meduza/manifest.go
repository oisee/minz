package meduza

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Manifest describes a compiled Meduza program (ADR 0060 §6): one image per
// CPU and the channels between them. `mz prog.nanz --meduza -o dir` writes it
// as Name.meduza.json next to the images.
type Manifest struct {
	Version  int               `json:"version"`
	Program  string            `json:"program"`
	CPUs     []ManifestCPU     `json:"cpus"`
	Channels []ManifestChannel `json:"channels"`
}

// ManifestCPU is one CPU's image.
type ManifestCPU struct {
	CPU   int    `json:"cpu"`
	Stage string `json:"stage,omitempty"` // empty: CPU 0 without a stage
	Image string `json:"image"`           // file name, relative to the manifest
	Load  int    `json:"load"`
	Entry int    `json:"entry"`
}

// ManifestChannel is one channel: number, ends, element width and type.
type ManifestChannel struct {
	N     int    `json:"n"`
	Name  string `json:"name"`
	From  int    `json:"from"`
	To    int    `json:"to"`
	Width int    `json:"width"`
	Type  string `json:"type"`
	Hash  string `json:"hash"` // over the canonical type description (hir.ElemCanon)
}

// ManifestVersion is the manifest format this package reads and writes.
const ManifestVersion = 1

// ReadManifest reads a manifest file.
func ReadManifest(path string) (*Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var mf Manifest
	if err := json.Unmarshal(data, &mf); err != nil {
		return nil, fmt.Errorf("%s: %v", path, err)
	}
	if mf.Version != ManifestVersion {
		return nil, fmt.Errorf("%s: manifest version %d, this reader knows %d", path, mf.Version, ManifestVersion)
	}
	return &mf, nil
}

// Machine builds a machine for the manifest with the given images (by CPU)
// and options, in the host order of ADR 0060 §6: connect channels and set
// widths, load every image, start CPU 0, start the others. NumCPUs is one
// more than the highest CPU in the manifest.
func (mf *Manifest) Machine(images map[int][]byte, opt Options) (*Machine, error) {
	n := 0
	for _, c := range mf.CPUs {
		if c.CPU+1 > n {
			n = c.CPU + 1
		}
		if images[c.CPU] == nil {
			return nil, fmt.Errorf("manifest %s: no image for cpu %d", mf.Program, c.CPU)
		}
	}
	if n == 0 {
		return nil, fmt.Errorf("manifest %s: no CPUs", mf.Program)
	}
	if opt.Compat {
		return nil, fmt.Errorf("manifest %s: compiled programs start in Meduza mode, not compatibility mode", mf.Program)
	}
	m := NewWith(n, opt)
	for _, ch := range mf.Channels {
		if ch.N < 0 || ch.N >= NumChannels || ch.From >= n || ch.To >= n || ch.From < 0 || ch.To < 0 || m.Channel(ch.N) != nil {
			return nil, fmt.Errorf("manifest %s: bad channel %d (%s)", mf.Program, ch.N, ch.Name)
		}
		m.Connect(ch.N, ch.From, ch.To).Width = ch.Width
	}
	for _, c := range mf.CPUs {
		m.CPUs[c.CPU].Load(uint16(c.Load), images[c.CPU])
	}
	// CPUs without an entry in the manifest stay asleep (a gap in the
	// numbering); NewWith started every CPU at PC 0, so stop them first.
	placed := map[int]bool{}
	for _, c := range mf.CPUs {
		placed[c.CPU] = true
	}
	for i := 0; i < n; i++ {
		if !placed[i] {
			m.CPUs[i].started = false
		}
	}
	for _, c := range mf.CPUs {
		if c.CPU == 0 {
			m.Start(0, uint16(c.Entry))
		}
	}
	for _, c := range mf.CPUs {
		if c.CPU != 0 {
			m.Start(c.CPU, uint16(c.Entry))
		}
	}
	return m, nil
}

// LoadManifest reads a manifest and its images (paths relative to the
// manifest) and builds the machine.
func LoadManifest(path string, opt Options) (*Machine, *Manifest, error) {
	mf, err := ReadManifest(path)
	if err != nil {
		return nil, nil, err
	}
	images := map[int][]byte{}
	for _, c := range mf.CPUs {
		bin, err := os.ReadFile(filepath.Join(filepath.Dir(path), c.Image))
		if err != nil {
			return nil, nil, err
		}
		images[c.CPU] = bin
	}
	m, err := mf.Machine(images, opt)
	return m, mf, err
}
