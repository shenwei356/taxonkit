// Copyright © 2026 Wei Shen. MIT license.

package cmd

import (
	"archive/zip"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/cespare/xxhash/v2"
	"github.com/suggest-go/suggest/pkg/dictionary"
	"github.com/suggest-go/suggest/pkg/store"
	"github.com/suggest-go/suggest/pkg/suggest"
)

// nameIndexPath separates dictionaries whose postings cannot be shared.
func nameIndexPath(dataDir string, scientific bool, ngram int) string {
	scope := "all"
	if scientific {
		scope = "scientific"
	}
	return filepath.Join(dataDir, fmt.Sprintf("name2taxid.%s.%d.idx", scope, ngram))
}

// checkNameIndexDir validates the output directory before creating a temporary index.
func checkNameIndexDir(dir string) error {
	dest, err := os.Stat(dir)
	if err != nil {
		return err
	}
	cwd, err := os.Stat(".")
	if err != nil {
		return err
	}
	if !dest.IsDir() || os.SameFile(dest, cwd) {
		return fmt.Errorf("choose a --data-dir other than the current directory to write the fuzzy name index")
	}
	return nil
}

// checkNameIndexOutput keeps query output from truncating the fuzzy index.
func checkNameIndexOutput(output, index string) error {
	if output == "-" {
		return nil
	}
	sameFile := func(a, b string) bool {
		first, err := os.Stat(a)
		if err != nil {
			return false
		}
		second, err := os.Stat(b)
		return err == nil && os.SameFile(first, second)
	}
	// Comparing parent directories also protects an index yet to be created.
	if (filepath.Base(output) == filepath.Base(index) && sameFile(filepath.Dir(output), filepath.Dir(index))) ||
		sameFile(output, index) {
		return fmt.Errorf("output file would overwrite the fuzzy name index: %s", output)
	}
	return nil
}

// fuzzyNameDictionary assigns stable document IDs to the names used in postings.
// Short names have no n-grams after adding the two boundary characters.
func fuzzyNameDictionary(taxids map[string][]uint32, ngram int) (dictionary.Dictionary, string) {
	names := make([]string, 0, len(taxids))
	for name := range taxids {
		if len(name)+2 >= ngram {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	hash := xxhash.New()
	for _, name := range names {
		hash.WriteString(name)
		hash.WriteString("\n") // names.dmp records cannot contain a newline
	}
	return dictionary.NewInMemoryDictionary(names), fmt.Sprintf("TaxonKit/name2taxid/v1/%d/%016x", ngram, hash.Sum64())
}

// nameIndexArchive adapts suggest's header and posting lists to one atomically
// replaceable file. The ZIP comment identifies the format and ordered dictionary.
type nameIndexArchive struct {
	reader *zip.Reader // used when loading a published index
	writer *zip.Writer // used when building a new index
}

// CreateOutput streams each index member directly into the archive.
func (a nameIndexArchive) CreateOutput(name string) (store.Output, error) {
	w, err := a.writer.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
	if err != nil {
		return nil, err
	}
	return store.NewBytesOutput(w), nil
}

// OpenInput reads a complete member, including verifying its ZIP checksum.
func (a nameIndexArchive) OpenInput(name string) (store.Input, error) {
	data, err := fs.ReadFile(a.reader, name)
	if err != nil {
		return nil, err
	}
	return store.NewBytesInput(data), nil
}

// writeNameIndex publishes a completed archive in the same directory.
// Readers opening the old file can finish using that generation.
func writeNameIndex(path, signature string, dict dictionary.Dictionary, desc suggest.IndexDescription, verbose bool) error {
	if err := checkNameIndexDir(filepath.Dir(path)); err != nil {
		return err
	}
	var start time.Time
	if verbose {
		start = time.Now()
		log.Infof("creating fuzzy name index: %s", path)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".name2taxid-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	z := zip.NewWriter(tmp)
	if err := z.SetComment(signature); err != nil {
		return err
	}
	if err := suggest.Index(nameIndexArchive{writer: z}, dict, desc.GetWriterConfig(), desc.GetIndexTokenizer()); err != nil {
		return err
	}
	if err := z.Close(); err != nil {
		return err
	}
	// Shared taxdumps should produce an index readable by the same users.
	source, err := os.Stat(filepath.Join(filepath.Dir(path), "names.dmp"))
	if err != nil {
		return err
	}
	if err := tmp.Chmod(0600 | source.Mode().Perm()&0044); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	if verbose {
		log.Infof("created fuzzy name index in %s: %s", time.Since(start).Round(time.Microsecond), path)
	}
	return nil
}

// loadedNameIndex holds the postings read independently of the current dictionary.
type loadedNameIndex struct {
	postings  suggest.NGramIndex
	readErr   error  // Only relevant if the dictionary matches.
	signature string // Identifies the ordered names used when building the index.
	older     bool   // The timestamp warning has already been reported.
}

// Build supplies the already loaded postings when the service attaches its dictionary.
func (idx *loadedNameIndex) Build() (suggest.NGramIndex, error) {
	return idx.postings, idx.readErr
}

// readNameIndex loads the archive without waiting for names.dmp. A bare
// fs.ErrNotExist means the index itself was missing when the file was opened.
func readNameIndex(path, nodesPath string, desc suggest.IndexDescription, verbose bool) (*loadedNameIndex, error) {
	file, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fs.ErrNotExist
	}
	if err != nil {
		return nil, fmt.Errorf("opening %s: %w; rebuild it with --update-index", path, err)
	}
	defer file.Close()
	// Stat the open file so the timestamp and postings belong to the same
	// generation even if --update-index replaces the file during a query.
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	nodes, err := os.Stat(nodesPath)
	if err != nil {
		return nil, err
	}
	older := info.ModTime().Before(nodes.ModTime())
	if older {
		log.Warningf("fuzzy name index %s is older than %s; run name2taxid with --update-index to refresh it", path, nodesPath)
	}
	var start time.Time
	if verbose {
		start = time.Now()
		log.Infof("loading fuzzy name index: %s", path)
	}
	archive, err := zip.NewReader(file, info.Size())
	if err != nil {
		return nil, fmt.Errorf("opening %s: %w; rebuild it with --update-index", path, err)
	}
	builder, err := suggest.NewBuilder(nameIndexArchive{reader: archive}, desc)
	if err != nil {
		return nil, err
	}
	postings, err := builder.Build()
	if err != nil {
		err = fmt.Errorf("reading %s: %w; rebuild it with --update-index", path, err)
	} else if verbose {
		log.Infof("loaded fuzzy name index in %s", time.Since(start).Round(time.Microsecond))
	}
	return &loadedNameIndex{postings: postings, readErr: err, signature: archive.Comment, older: older}, nil
}

// service uses saved postings only if their document IDs match the current names.
func (idx *loadedNameIndex) service(path, signature string, dict dictionary.Dictionary, desc suggest.IndexDescription, verbose bool) (*suggest.Service, error) {
	if idx.signature == signature {
		if dict.Size() == 0 {
			return nil, nil
		}
		service := suggest.NewService()
		return service, service.AddIndex(desc.Name, dict, idx)
	}
	idx.postings = nil // Release stale postings before building their replacement.
	if !idx.older {
		log.Warningf("outdated fuzzy name index %s; run --update-index to refresh it", path)
	}

	if dict.Size() == 0 {
		return nil, nil
	}
	if verbose {
		log.Infof("building fuzzy name index in memory")
	}
	builder, err := suggest.NewRAMBuilder(dict, desc)
	if err != nil {
		return nil, err
	}
	service := suggest.NewService()
	return service, service.AddIndex(desc.Name, dict, builder)
}
