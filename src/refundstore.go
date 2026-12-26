package main

// The refund records of this till: one file (blob) per refund. A list in one
// storage value lost records when two refunds ran at once and had room for
// eight. A record is written AND read back before SumUp is asked; without it
// nothing is sent. "ri-<payment>-<refund>" files find the refunds of a payment,
// "rs-<sale>-<refund>" files those of a sale (v1.14.3).
//
// The list of v1.6.0 to v1.13.0 is still read, never written.

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// States of a refund (or of one leg of it).
const (
	refundSending = "sending" // asked, no answer seen: open
	refundDone    = "done"
	// Another refund of the same payment settled this one:
	refundFound = "found" // SumUp shows that it went through; the till was never told
	refundTaken = "taken" // only v1.14.0 wrote this: its money was recorded under another refund id
	refundVoid  = "void"  // it never went through: SumUp took the whole payment back after it, or the manager says so
)

const refundsKey = "refunds" // the old list

type refundStore struct {
	kv    kvStore
	blobs blobStore
}

func refundsOf(kv kvStore, links linkStore) refundStore {
	return refundStore{kv: kv, blobs: links.blobs}
}

func shortHash(s string, n int) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s)))[:n] }

func recordName(id string) string { return "rf-" + shortHash(id, 40) }

func indexPrefix(ref string) string { return "ri-" + shortHash(ref, 20) + "-" }

func saleIndexPrefix(sale string) string { return "rs-" + shortHash(sale, 20) + "-" }

// oldList reads the old list. A storage fault may have left two versions
// (storage and fallback file): a refund that is done in one of them is done.
func (st refundStore) oldList() []refundRecord {
	values := []string{st.kv.get(refundsKey)}
	if o, ok := st.kv.(overflowKV); ok {
		values = o.versions(refundsKey)
	}
	var out []refundRecord
	at := map[string]int{}
	for _, v := range values {
		var l []refundRecord
		_ = json.Unmarshal([]byte(v), &l)
		for _, r := range l {
			i, seen := at[r.ID]
			switch {
			case !seen:
				at[r.ID] = len(out)
				out = append(out, r)
			case r.State == refundDone:
				out[i] = r
			}
		}
	}
	return out
}

func (st refundStore) file(name string) (rec refundRecord, found bool, err error) {
	if st.blobs == nil {
		return rec, false, nil
	}
	b, found, err := st.blobs.get(name)
	if err != nil || !found {
		return rec, false, err
	}
	return rec, true, json.Unmarshal(b, &rec)
}

// byID: found=false = never sent. An error means that we do not know.
func (st refundStore) byID(id string) (rec refundRecord, found bool, err error) {
	if id == "" {
		return rec, false, nil
	}
	if rec, found, err = st.file(recordName(id)); err != nil || found {
		return rec, found && rec.State != "", err
	}
	for _, r := range st.oldList() {
		if r.ID == id {
			return r, true, nil
		}
	}
	return rec, false, nil
}

// all returns the records for which want(file name of the index) is true, plus
// the old list; nil want = every record.
func (st refundStore) all(index string) ([]refundRecord, error) {
	var out []refundRecord
	have := map[string]bool{}
	if st.blobs != nil {
		names, err := st.blobs.list()
		if err != nil {
			return nil, err
		}
		for _, n := range names {
			file := n
			if index != "" {
				rest, ok := strings.CutPrefix(n, index)
				if !ok {
					continue
				}
				file = "rf-" + rest
			} else if !strings.HasPrefix(n, "rf-") {
				continue
			}
			rec, found, err := st.file(file)
			if err != nil {
				return nil, err
			}
			if found && rec.State != "" {
				out = append(out, rec)
			}
		}
	}
	for _, r := range st.oldList() {
		_, found, err := st.file(recordName(r.ID))
		if err != nil { // its newest state is not known: open, but only on its own payments
			r.State, found = refundSending, false
			for i := range r.Legs {
				r.Legs[i].State = refundSending
			}
		}
		if !found && !have[r.ID] {
			have[r.ID] = true
			out = append(out, r)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At < out[j].At })
	return out, nil
}

// load is every record, oldest first (tests).
func (st refundStore) load() []refundRecord {
	l, _ := st.all("")
	return l
}

// part is one refund on one payment: a whole record or one leg of it.
type part struct {
	rec refundRecord
	leg int // -1 = the whole record
}

func (p *part) get() legRecord {
	if p.leg >= 0 {
		return p.rec.Legs[p.leg]
	}
	r := p.rec
	return legRecord{Ref: r.Ref, Amount: r.Amount, State: r.State, At: r.At, Ev: r.Ev, Said: r.Said}
}

func (p *part) set(l legRecord) {
	if p.leg >= 0 {
		p.rec.Legs[p.leg] = l
		return
	}
	p.rec.Amount, p.rec.State, p.rec.At, p.rec.Ev, p.rec.Said = l.Amount, l.State, l.At, l.Ev, l.Said
}

// on returns every refund on the payment ref except refund id's own.
func (st refundStore) on(ref, id string) ([]part, error) {
	recs, err := st.all(indexPrefix(ref))
	if err != nil {
		return nil, err
	}
	var out []part
	for _, r := range recs {
		if r.ID == id && id != "" {
			continue
		}
		if len(r.Legs) == 0 && r.Ref == ref {
			out = append(out, part{r, -1})
		}
		for i, l := range r.Legs {
			if l.Ref == ref && l.State != "" {
				out = append(out, part{r, i})
			}
		}
	}
	return out, nil
}

// saleRefs lists the payments of the refunds of a sale, refund id's own left
// out. A record from before v1.14.3 names no sale and is not here: which sale it
// is of is not known, and it must not stop other sales.
func (st refundStore) saleRefs(sale, id string) (refs []string, err error) {
	if sale == "" {
		return nil, nil
	}
	recs, err := st.all(saleIndexPrefix(sale))
	for _, r := range recs {
		if r.ID == id || r.Sale != sale {
			continue // the old list is not of this sale
		}
		if len(r.Legs) == 0 {
			refs = append(refs, r.Ref)
		}
		for _, l := range r.Legs {
			refs = append(refs, l.Ref)
		}
	}
	return refs, err
}

// nameSale writes down the sale of an open refund from before v1.14.3.
func (st refundStore) nameSale(rec *refundRecord, p eventPayload) {
	if rec.Sale == "" && p.OriginalSaleID != "" {
		rec.Sale = p.OriginalSaleID
		_ = st.save(*rec) // not saved: it stays one of an unknown sale
	}
}

// update changes one part, on the newest version of its record.
func (st refundStore) update(p part, change func(*legRecord)) error {
	rec, found, err := st.byID(p.rec.ID)
	if err != nil || !found || p.leg >= len(rec.Legs) {
		return errors.Join(err, errors.New("refund record is gone"))
	}
	p.rec = rec
	l := p.get()
	change(&l)
	p.set(l)
	return st.save(p.rec)
}

// save writes rec and reads it back; State "" forgets it.
func (st refundStore) save(rec refundRecord) error {
	err := st.write(rec)
	if err != nil {
		logf("sumup: could not save the refund record: %v", err)
	}
	return err
}

func (st refundStore) write(rec refundRecord) error {
	if st.blobs == nil {
		return errors.New("no file store")
	}
	name := recordName(rec.ID)
	refs := map[string]bool{rec.Ref: true}
	for _, l := range rec.Legs {
		refs[l.Ref] = true
	}
	index := func(ref string) string { return indexPrefix(ref) + strings.TrimPrefix(name, "rf-") }
	if rec.State != "" {
		for ref := range refs {
			if err := st.putChecked(index(ref), []byte("1")); err != nil {
				return err
			}
		}
		if rec.Sale != "" {
			if err := st.putChecked(saleIndexPrefix(rec.Sale)+strings.TrimPrefix(name, "rf-"), []byte("1")); err != nil {
				return err
			}
		}
	}
	b, _ := json.Marshal(rec)
	if err := st.putChecked(name, b); err != nil {
		return err
	}
	if rec.State == "" {
		for _, r := range st.oldList() {
			if r.ID == rec.ID {
				return nil // the empty file hides the old entry
			}
		}
		_ = st.blobs.del(name) // an empty record says the same
	}
	return nil
}

func (st refundStore) putChecked(name string, b []byte) error {
	if cur, found, err := st.blobs.get(name); err == nil && found && bytes.Equal(cur, b) {
		return nil
	}
	if err := st.blobs.put(name, b); err != nil {
		return err
	}
	cur, found, err := st.blobs.get(name)
	if err != nil || !found || !bytes.Equal(cur, b) {
		return errors.Join(err, errors.New("the record does not read back"))
	}
	return nil
}
