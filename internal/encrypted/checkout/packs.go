package checkout

import (
	"context"
	"crypto/sha256"
	"encoding/hex"

	"github.com/ontopix/engram/internal/encrypted/bundle"
	"github.com/ontopix/engram/internal/gitraw"
)

// Never install an incoming pack. Build new full-object packs only from
// the verified closure. Leave room for zlib and the per-object framing
// below the same file limit used by receipt verification and recovery.
const packTarget = 24 << 20

func (p *inventoryPlan) writePacks(ctx context.Context, dir string) error {
	part := make(map[gitraw.OID]gitraw.Object)
	used := 0
	for id, obj := range p.objects {
		if ctx.Err() != nil {
			return failure(ctx, ErrCanceled)
		}
		cost := len(obj.Data) + 256
		if cost > packTarget {
			return ErrLimit
		}
		if used+cost > packTarget || len(part) >= bundle.ScopedLimits().Objects {
			if err := p.writePack(ctx, dir, part); err != nil {
				return err
			}
			clear(part)
			used = 0
		}
		part[id] = obj
		used += cost
	}
	return p.writePack(ctx, dir, part)
}

func (p *inventoryPlan) writePack(ctx context.Context, dir string, part map[gitraw.OID]gitraw.Object) error {
	pack, err := bundle.ObjectPack(ctx, p.tip.Format(), part)
	if err != nil {
		return failure(ctx, ErrInvalid)
	}
	defer clear(pack)
	width := p.tip.Format().HexWidth() / 2
	if len(pack) > maxFile || len(pack) <= width || len(p.entries)+2 > maxEntries {
		return ErrLimit
	}
	id := hex.EncodeToString(pack[len(pack)-width:])
	stem := ".git/objects/pack/pack-" + id
	if _, exists := p.entries[stem+".pack"]; exists {
		return ErrInvalid
	}
	p.entries[stem+".pack"] = entry{content: sha256.Sum256(pack)}
	p.entries[stem+".idx"] = entry{}
	out, err := run(ctx, dir, pack, 128, "index-pack", "--stdin", "--threads=1", "--no-rev-index")
	if err != nil || string(out) != "pack\t"+id+"\n" {
		return failure(ctx, ErrInvalid)
	}
	// Recheck the index itself. The subsequent closed-directory inspection
	// binds both files to the receipt, then compareObjects independently
	// verifies every installed object against the original inventory.
	if _, err := run(ctx, dir, nil, 0, "index-pack", "--verify", "--threads=1", "--no-rev-index", stem+".pack"); err != nil {
		return failure(ctx, ErrInvalid)
	}
	return nil
}
