// Copyright © 2016-2022 Wei Shen <shenwei356@gmail.com>
//
// Permission is hereby granted, free of charge, to any person obtaining a copy
// of this software and associated documentation files (the "Software"), to deal
// in the Software without restriction, including without limitation the rights
// to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
// copies of the Software, and to permit persons to whom the Software is
// furnished to do so, subject to the following conditions:
//
// The above copyright notice and this permission notice shall be included in
// all copies or substantial portions of the Software.
//
// THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
// IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
// FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
// AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
// LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
// OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN
// THE SOFTWARE.

package cmd

import (
	"bufio"
	"bytes"
	"math"
	"slices"
	"sort"
	"strconv"

	"github.com/shenwei356/xopen"
)

// labelPeriod is a run of consecutive archives with the same name or rank.
type labelPeriod struct {
	value       string
	first, last int16 // inclusive archive versions
	present     bool  // distinguishes an empty label from an unused slot
}

// labelHistory retains one current period per TaxId and older periods only
// for labels that changed or disappeared and later returned.
type labelHistory struct {
	dense     []labelPeriod            // directly indexed for a densely populated prefix of TaxIds
	sparse    map[uint32]labelPeriod   // all other TaxIds
	older     map[uint32][]labelPeriod // superseded periods, in archive order
	size      int                      // distinct TaxIds seen across archives
	nextCheck uint64                   // reconsider the dense prefix when the number of TaxIds doubles
}

// latest returns the last observed label, or a zero period for an unseen TaxId.
func (h *labelHistory) latest(id uint32) labelPeriod {
	if uint64(id) < uint64(len(h.dense)) {
		return h.dense[id]
	}
	return h.sparse[id]
}

// packDense moves common low TaxIds out of the hash table. An isolated high
// TaxId cannot force a large allocation because at least half the slots must be used.
func (h *labelHistory) packDense() {
	if h.size == 0 || uint64(h.size) < h.nextCheck {
		return
	}
	h.nextCheck = 2 * uint64(h.size)
	limit := min(h.nextCheck, uint64(math.MaxInt))
	length := len(h.dense)
	used := h.size - len(h.sparse)
	for id := range h.sparse {
		if uint64(id) < limit {
			length = max(length, int(id)+1)
			used++
		}
	}
	if length == len(h.dense) || uint64(used)*2 < uint64(length) {
		return
	}
	dense := make([]labelPeriod, length)
	copy(dense, h.dense)
	sparse := make(map[uint32]labelPeriod, h.size-used)
	for id, p := range h.sparse {
		if uint64(id) < uint64(length) {
			dense[id] = p
		} else {
			sparse[id] = p
		}
	}
	h.dense, h.sparse = dense, sparse
}

// record consumes a borrowed dump field. Only distinct retained values need a copy.
func (h *labelHistory) record(id uint32, version int16, value []byte) {
	p := h.latest(id)
	if !p.present || p.last < version-1 || p.value != string(value) {
		// A duplicate row overwrites the value for this archive only.
		if p.present && p.first < version {
			p.last = min(p.last, version-1)
			h.older[id] = append(h.older[id], p)
		}
		if !p.present {
			h.size++
		}
		p = labelPeriod{value: string(value), first: version, present: true}
	}
	p.last = version
	if uint64(id) < uint64(len(h.dense)) {
		h.dense[id] = p
	} else {
		h.sparse[id] = p
	}
}

// load streams scientific names or node ranks into history. When reading nodes,
// it also fills the current parent map. The field positions match NCBI dump rows.
func (h *labelHistory) load(path string, version int16, tree map[uint32]uint32) {
	if h.sparse == nil {
		h.sparse = make(map[uint32]labelPeriod, mapInitialSize)
		h.older = make(map[uint32][]labelPeriod)
	}
	fh, err := xopen.Ropen(path)
	checkError(err)
	defer func() { checkError(fh.Close()) }()
	scanner := bufio.NewScanner(fh)
	var fields [7][]byte
	n := 7 // names.dmp needs the name class in field 7
	if tree != nil {
		n = 5 // nodes.dmp needs the rank in field 5
	}
	for scanner.Scan() {
		line := scanner.Bytes()
		complete := true
		for i := range n {
			pos := bytes.IndexByte(line, '\t')
			if pos < 0 {
				complete = false
				break
			}
			fields[i], line = line[:pos], line[pos+1:]
		}
		if !complete || (tree == nil && string(fields[6]) != "scientific name") {
			continue
		}
		id, err := strconv.Atoi(string(fields[0]))
		if err != nil {
			continue
		}
		if tree == nil {
			h.record(uint32(id), version, fields[2])
		} else if parent, err := strconv.Atoi(string(fields[2])); err == nil {
			tree[uint32(id)] = uint32(parent)
			h.record(uint32(id), version, fields[4])
		}
	}
	checkError(scanner.Err())
	h.packDense()
}

// at returns the label in an archive, including an empty value in gaps.
func (h *labelHistory) at(id uint32, version int16) string {
	p := h.latest(id)
	if version < p.first {
		periods := h.older[id]
		i := sort.Search(len(periods), func(i int) bool { return periods[i].last >= version })
		if i == len(periods) || version < periods[i].first {
			return ""
		}
		return periods[i].value
	}
	if version > p.last {
		return ""
	}
	return p.value
}

// changed compares an earlier archive with the one most recently recorded.
func (h *labelHistory) changed(id uint32, before, now int16) bool {
	p := h.latest(id)
	if p.last == now {
		return before < p.first && h.at(id, before) != p.value
	}
	return h.at(id, before) != ""
}

// changelogLineage returns the root-to-leaf TaxIds for a shared branch.
func changelogLineage(tree map[uint32]uint32, id uint32) []uint32 {
	var buf []uint32
	for {
		parent, ok := tree[id]
		if !ok {
			break
		}
		buf = append(buf, id)
		if parent == 1 {
			break
		}
		id = parent
	}
	slices.Reverse(buf)
	return buf
}

// changelogBranch caches the path shared by siblings and the first archive
// since which all ancestor names on that path have remained unchanged.
type changelogBranch struct {
	ids        []uint32
	namesSince int16
}

// Top-level nodes have a known lineage with no ancestors.
var topLevelBranch = changelogBranch{}

// branchFor returns the current path to the parent. Root is excluded from
// descendants' lineages, matching the taxdump convention used by this command.
func branchFor(parent uint32, tree map[uint32]uint32, branches map[uint32]*changelogBranch, names *labelHistory, now int16) *changelogBranch {
	if parent == 1 {
		return &topLevelBranch
	}
	if branch, ok := branches[parent]; ok {
		return branch
	}
	branch := &changelogBranch{ids: changelogLineage(tree, parent)}
	for _, id := range branch.ids {
		p := names.latest(id)
		if !p.present {
			continue
		}
		if p.last == now {
			branch.namesSince = max(branch.namesSince, p.first)
		} else {
			branch.namesSince = max(branch.namesSince, p.last+1)
		}
	}
	branches[parent] = branch
	return branch
}

// changeType checks the ancestors separately from the leaf name. The leaf TaxId
// is the event map key and is therefore identical in both versions.
func (b *changelogBranch) changeType(old *changelogBranch, names *labelHistory, now, before int16, renamed bool) TaxidChangeCode {
	if old == nil || len(b.ids) != len(old.ids) {
		return TaxidLineageChangedLen
	}
	if !slices.Equal(b.ids, old.ids) {
		return TaxidLineageChangedTax
	}
	if renamed {
		return TaxidLineageChangedLin
	}
	if before < b.namesSince {
		for _, id := range b.ids {
			if names.changed(id, before, now) {
				return TaxidLineageChangedLin
			}
		}
	}
	return TaxidUnchanged
}

// changelogEvent stores ancestors once per branch; the map key supplies the leaf.
type changelogEvent struct {
	version, source int16 // event archive and source archive for labels
	change          TaxidChangeCode
	branch          *changelogBranch // nil when the lineage is unknown
	values          []uint32         // MERGE destination or ABSORB sources
}

// changelogEvents sorts a TaxId's events by archive and change code.
type changelogEvents []changelogEvent

func (e changelogEvents) Len() int      { return len(e) }
func (e changelogEvents) Swap(i, j int) { e[i], e[j] = e[j], e[i] }
func (e changelogEvents) Less(i, j int) bool {
	return e[i].version < e[j].version || (e[i].version == e[j].version && e[i].change < e[j].change)
}
