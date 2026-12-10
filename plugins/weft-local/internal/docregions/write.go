package docregions

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"wefthq.dev/weft/internal/storepaths"
)

type documentUpdate struct {
	doc  *document
	data []byte
}

type preparedUpdate struct {
	update      documentUpdate
	temp        string
	destination *storepaths.CheckedDestination
}

func buildUpdates(snapshot repositorySnapshot, outputs map[string][]byte) []documentUpdate {
	var updates []documentUpdate
	for _, path := range sortedDocumentPaths(snapshot.docs) {
		doc := snapshot.docs[path]
		if len(doc.Regions) == 0 {
			continue
		}
		regions := append([]region(nil), doc.Regions...)
		sort.Slice(regions, func(i, j int) bool { return regions[i].BodyStart > regions[j].BodyStart })
		data := append([]byte(nil), doc.Data...)
		for _, parsed := range regions {
			output, ok := outputs[parsed.ID]
			if !ok {
				continue
			}
			replaced := make([]byte, 0, len(data)-(parsed.BodyEnd-parsed.BodyStart)+len(output))
			replaced = append(replaced, data[:parsed.BodyStart]...)
			replaced = append(replaced, output...)
			replaced = append(replaced, data[parsed.BodyEnd:]...)
			data = replaced
		}
		if !bytes.Equal(data, doc.Data) {
			updates = append(updates, documentUpdate{doc: doc, data: data})
		}
	}
	return updates
}

func commitUpdates(updates []documentUpdate, renameFile func(string, string) error) ([]string, *Finding) {
	if len(updates) == 0 {
		return []string{}, nil
	}
	nativeRename := renameFile == nil
	checked := make(map[string]*storepaths.CheckedDestination, len(updates))
	defer func() {
		for _, destination := range checked {
			_ = destination.Close()
		}
	}()
	for _, update := range updates {
		destination, err := storepaths.RefuseProtectedDestination(update.doc.WritePath, nil, nil)
		if err != nil {
			finding := writeFailure(update.doc.Path, "protected destination", err)
			return nil, &finding
		}
		checked[update.doc.WritePath] = destination
	}
	for _, update := range updates {
		if update.doc.Mode&0o222 == 0 {
			finding := operationalFinding(
				"target_read_only", update.doc.Path, "", "Target document has no writable permission bits.",
				"Make every changed target writable before syncing.",
			)
			return nil, &finding
		}
		if finding := verifyUnchanged(update.doc); finding != nil {
			return nil, finding
		}
	}

	prepared := make([]preparedUpdate, 0, len(updates))
	cleanup := func() {
		for _, item := range prepared {
			_ = item.destination.Root.Remove(item.temp)
		}
	}
	for _, update := range updates {
		destination := checked[update.doc.WritePath]
		tempPath := ".weft-doc-regions-" + rand.Text() + ".tmp"
		tmp, err := destination.Root.OpenFile(tempPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if err != nil {
			cleanup()
			finding := writeFailure(update.doc.Path, "create same-directory temporary file", err)
			return nil, &finding
		}
		prepared = append(prepared, preparedUpdate{update: update, temp: tempPath, destination: destination})
		if err := tmp.Chmod(os.FileMode(update.doc.Mode)); err != nil {
			_ = tmp.Close()
			cleanup()
			finding := writeFailure(update.doc.Path, "preserve target permissions", err)
			return nil, &finding
		}
		if _, err := tmp.Write(update.data); err != nil {
			_ = tmp.Close()
			cleanup()
			finding := writeFailure(update.doc.Path, "write temporary file", err)
			return nil, &finding
		}
		if err := tmp.Sync(); err != nil {
			_ = tmp.Close()
			cleanup()
			finding := writeFailure(update.doc.Path, "sync temporary file", err)
			return nil, &finding
		}
		if err := tmp.Close(); err != nil {
			cleanup()
			finding := writeFailure(update.doc.Path, "close temporary file", err)
			return nil, &finding
		}
	}

	for _, item := range prepared {
		if finding := verifyUnchanged(item.update.doc); finding != nil {
			cleanup()
			return nil, finding
		}
	}
	changed := make([]string, 0, len(prepared))
	for _, item := range prepared {
		err := item.destination.VerifyPath()
		if err == nil {
			if nativeRename {
				err = item.destination.Root.Rename(item.temp, item.destination.Name)
			} else {
				err = renameFile(filepath.Join(item.destination.Root.Name(), item.temp), item.destination.Path)
			}
		}
		if err != nil {
			cleanup()
			finding := writeFailure(item.update.doc.Path, "atomically replace target", err)
			return changed, &finding
		}
		changed = append(changed, item.update.doc.Path)
	}
	sort.Strings(changed)
	return changed, nil
}

func verifyUnchanged(doc *document) *Finding {
	current, err := os.ReadFile(doc.WritePath)
	if err != nil {
		finding := writeFailure(doc.Path, "re-read target before write", err)
		return &finding
	}
	if sha256.Sum256(current) != doc.Hash {
		finding := operationalFinding(
			"concurrent_edit", doc.Path, "", "Target changed after the read phase; sync refused to clobber it.",
			"Review the concurrent edit and rerun sync.",
		)
		return &finding
	}
	return nil
}

func writeFailure(path, action string, err error) Finding {
	return operationalFinding(
		"write_failed", path, "", fmt.Sprintf("Cannot %s: %v", action, err),
		"Fix target and directory permissions, then rerun sync.",
	)
}
