package install

import (
	"fmt"

	"wefthq.dev/weft/internal/plugin/assets"
)

// ManagedSkillProvenance is the metadata carried by a managed skill's
// `<!-- weft-managed: ... -->` header. Source is the header's
// `<plugin>/<source-id>` value and Hash is its short content hash.
type ManagedSkillProvenance struct {
	Plugin string
	Stem   string
	Source string
	Hash   string
}

// RenderManagedSkill renders the managed skill artifact used by the
// open-standard Agent Skills installers and returns its provenance header
// values alongside the rendered bytes.
func RenderManagedSkill(s *assets.MergedSkill, readSourceFile func(plugin, path string) ([]byte, error)) ([]byte, ManagedSkillProvenance, error) {
	rendered, header, err := renderManagedSkill(s, readSourceFile)
	if err != nil {
		return nil, ManagedSkillProvenance{}, err
	}
	return rendered, ManagedSkillProvenance{
		Plugin: header.SourcePlugin,
		Stem:   header.stem(),
		Source: header.SourcePlugin + "/" + header.SourceID,
		Hash:   header.ContentHashShort,
	}, nil
}

func renderManagedSkill(s *assets.MergedSkill, readSourceFile func(plugin, path string) ([]byte, error)) ([]byte, provenanceHeader, error) {
	src, err := readSourceFile(s.SourcePlugin, s.Path)
	if err != nil {
		return nil, provenanceHeader{}, fmt.Errorf("read skill %s/%s from %s: %w", s.SourcePlugin, s.SourceID, s.Path, err)
	}
	_, body := splitFrontmatter(src)
	header := provenanceHeader{
		SourcePlugin:  s.SourcePlugin,
		SourceID:      s.SourceID,
		RequestedStem: s.RequestedInstallStem,
		FinalStem:     s.InstallFilename,
	}
	header.ContentHashShort = "sha256:000000000000"
	pass1 := renderWithProvenance([]byte(synthesizeAgentSkillFrontmatter(s)), body, header)
	header.ContentHashShort = shortHash(hashContent(pass1))
	return renderWithProvenance([]byte(synthesizeAgentSkillFrontmatter(s)), body, header), header, nil
}
