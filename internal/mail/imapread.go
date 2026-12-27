package mail

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/emersion/go-imap/v2"
)

func uidOf(id string) imap.UID {
	n, _ := strconv.ParseUint(id, 10, 32)
	return imap.UID(n)
}

func idOfUID(uid imap.UID) string { return strconv.FormatUint(uint64(uid), 10) }

func (b *imapBox) refused(err error) bool {
	var no *imap.Error
	return errors.As(err, &no) && !busy(err)
}

func (b *imapBox) fetch(ctx context.Context, t *taker, l letter) (bool, error) {
	uid := uidOf(l.id)
	found, err := b.Fetch(imap.UIDSetNum(uid), &imap.FetchOptions{UID: true, RFC822Size: true}).Collect()
	if err != nil || len(found) == 0 {
		return false, err
	}
	l.size = found[0].RFC822Size
	return true, b.hand(ctx, t, uid, l)
}

func (b *imapBox) personal(_ context.Context, ids []string) ([]string, error) {
	uids, refused := make([]int64, len(ids)), 0
	for i, id := range ids {
		uids[i] = int64(uidOf(id))
	}
	found, err := b.personalOf(uids, &refused)
	left := make([]string, len(found))
	for i, uid := range found {
		left[i] = strconv.FormatInt(uid, 10)
	}
	return left, err
}

func (b *imapBox) beginning(_ context.Context, id string) (string, error) {
	uid := uidOf(id)
	list, err := b.Fetch(imap.UIDSetNum(uid), &imap.FetchOptions{UID: true, BodyStructure: &imap.FetchItemBodyStructure{Extended: true}}).Collect()
	if err != nil || len(list) == 0 || list[0].BodyStructure == nil {
		return "", err
	}
	at, part := visiblePart(list[0].BodyStructure)
	if part == nil {
		return "", nil
	}
	section := &imap.FetchItemBodySection{Part: at, Peek: true, Partial: &imap.SectionPartial{Size: judgeBytes}}
	list, err = b.Fetch(imap.UIDSetNum(uid), &imap.FetchOptions{UID: true, BodySection: []*imap.FetchItemBodySection{section}}).Collect()
	if err != nil || len(list) == 0 || len(list[0].BodySection) == 0 {
		return "", err
	}
	return readable(list[0].BodySection[0].Bytes, part.Encoding, part.Params["charset"], strings.EqualFold(part.Subtype, "html")), nil
}

// visiblePart finds the text that a person would read first.
func visiblePart(mail imap.BodyStructure) (best []int, part *imap.BodyStructureSinglePart) {
	mail.Walk(func(at []int, x imap.BodyStructure) bool {
		s, ok := x.(*imap.BodyStructureSinglePart)
		if !ok || !strings.EqualFold(s.Type, "text") || s.Filename() != "" {
			return true
		}
		// Plain text hides nothing, so it is preferred.
		if part == nil || strings.EqualFold(s.Subtype, "plain") && !strings.EqualFold(part.Subtype, "plain") {
			best, part = append([]int(nil), at...), s
		}
		return true
	})
	return best, part
}

// beginnings needs few requests. The server may refuse all for the sake of one,
// then they are missing in the result.
func (b *imapBox) beginnings(_ context.Context, ids []string) (map[string]string, error) {
	texts := map[string]string{}
	var all imap.UIDSet
	for _, id := range ids {
		all.AddNum(uidOf(id))
	}
	list, err := b.Fetch(all, &imap.FetchOptions{UID: true, BodyStructure: &imap.FetchItemBodyStructure{Extended: true}}).Collect()
	if err != nil {
		return texts, single(err)
	}
	parts := map[imap.UID]*imap.BodyStructureSinglePart{}
	sets, places := map[string]*imap.UIDSet{}, map[string][]int{}
	for _, m := range list {
		if m.BodyStructure == nil {
			continue
		}
		at, part := visiblePart(m.BodyStructure)
		if part == nil {
			texts[idOfUID(m.UID)] = ""
			continue
		}
		place := fmt.Sprint(at)
		if sets[place] == nil {
			sets[place], places[place] = &imap.UIDSet{}, at
		}
		sets[place].AddNum(m.UID)
		parts[m.UID] = part
	}
	for place, set := range sets {
		section := &imap.FetchItemBodySection{Part: places[place], Peek: true, Partial: &imap.SectionPartial{Size: judgeBytes}}
		list, err := b.Fetch(*set, &imap.FetchOptions{UID: true, BodySection: []*imap.FetchItemBodySection{section}}).Collect()
		if err != nil {
			if err = single(err); err != nil {
				return texts, err
			}
			continue
		}
		for _, m := range list {
			if part := parts[m.UID]; part != nil && len(m.BodySection) > 0 {
				texts[idOfUID(m.UID)] = readable(m.BodySection[0].Bytes, part.Encoding, part.Params["charset"], strings.EqualFold(part.Subtype, "html"))
			}
		}
	}
	return texts, nil
}

// single drops the error if asking for one at a time may help.
func single(err error) error {
	var no *imap.Error
	if errors.As(err, &no) && !busy(err) {
		return nil
	}
	return err
}

// personalOf returns those of the mails whose head was read and names no list. A
// server may refuse many for the sake of one, so they are then asked for in
// halves. What cannot be read at all is not among them, so nobody looks at it.
func (b *imapBox) personalOf(uids []int64, refused *int) ([]int64, error) {
	var set imap.UIDSet
	for _, uid := range uids {
		set.AddNum(imap.UID(uid))
	}
	list, err := b.Fetch(set, &imap.FetchOptions{UID: true, BodySection: []*imap.FetchItemBodySection{{Specifier: imap.PartSpecifierHeader, HeaderFields: []string{"List-Unsubscribe", "List-Id", "Precedence"}, Peek: true}}}).Collect()
	found := []int64{}
	if err != nil {
		if *refused++; single(err) != nil || *refused > headRefusals {
			return nil, err
		}
		if len(uids) == 1 {
			return found, nil
		}
		for _, half := range [][]int64{uids[:len(uids)/2], uids[len(uids)/2:]} {
			some, err := b.personalOf(half, refused)
			if err != nil {
				return nil, err
			}
			found = append(found, some...)
		}
		return found, nil
	}
	for _, m := range list {
		if len(m.BodySection) > 0 && !fromList.Match(m.BodySection[0].Bytes) {
			found = append(found, int64(m.UID))
		}
	}
	return found, nil
}
