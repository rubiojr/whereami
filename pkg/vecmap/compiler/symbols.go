package compiler

import (
	"slices"
	"unsafe"

	"github.com/rubiojr/whereami/pkg/vecmap/geometry"
	"github.com/rubiojr/whereami/pkg/vecmap/glyph"
	"github.com/rubiojr/whereami/pkg/vecmap/placement"
	"github.com/rubiojr/whereami/pkg/vecmap/scene"
	"github.com/rubiojr/whereami/pkg/vecmap/sprite"
)

// SymbolPlan records the quads a build packed in SymbolMesh: for each symbol
// whose quads lie there, in packing order, what they were packed from and
// where they lie. A later build whose symbols pack the same quads borrows the
// mesh instead of packing them again; see FragmentBuilder.BorrowSymbols. It
// is immutable once published and holds no geometry, only the text layouts
// it compares.
type SymbolPlan struct {
	format  symbolFormat
	symbols []plannedSymbol
}

// symbolFormat is how a builder packs symbol quads.
type symbolFormat struct{ indexed, packed, short bool }

// plannedSymbol is one symbol of a SymbolPlan: its quads and the ranges of
// SymbolMesh its icon and text draw.
type plannedSymbol struct {
	quads      symbolQuads
	icon, text symbolRange
}

// symbolQuads is what one symbol's quads are packed from. Symbols with the
// same quads pack the same vertices. The layer order keeps the packing order
// of a layer's passes.
type symbolQuads struct {
	order  int
	anchor geometry.Point
	icon   iconQuad
	text   textQuads
}

// iconQuad is how an icon's quad is packed: its corners, offset and angle.
// Zero when the icon packs none.
type iconQuad struct {
	corners [4]float64 // left, top, right, bottom
	offset  geometry.Point
	angle   float64
	packed  bool
}

// textQuads is how a label's text quads are packed: its layout's mesh,
// moved by offset and turned by angle, first for a halo if it has one. Zero
// when it has no text to pack.
type textQuads struct {
	layout *glyph.PreparedLayout
	offset geometry.Point
	angle  float64
	halo   bool
}

// symbolRange is a range of a mesh's elements that one icon or text draws,
// in one segment with ShortIndices.
type symbolRange struct {
	first, count, base uint32
	layout             scene.Layout
}

// RetainedBytes charges the plan's slices, not the layouts it shares with the
// text of its build.
func (p *SymbolPlan) RetainedBytes() uint64 {
	if p == nil {
		return 0
	}
	return uint64(unsafe.Sizeof(*p)) + uint64(cap(p.symbols))*uint64(unsafe.Sizeof(plannedSymbol{}))
}

func (q symbolQuads) same(other symbolQuads) bool {
	return q.order == other.order && q.anchor == other.anchor && q.icon == other.icon && q.text.offset == other.text.offset &&
		q.text.angle == other.text.angle && q.text.halo == other.text.halo && sameLayoutMesh(q.text.layout, other.text.layout)
}

// sameLayoutMesh reports whether two layouts pack the same quads: the same
// layout, or meshes with the same vertices, as when the text is laid out
// again at another size with unit meshes.
func sameLayoutMesh(a, b *glyph.PreparedLayout) bool {
	if a == b {
		return true
	}
	return a != nil && b != nil && slices.Equal(a.Vertices, b.Vertices) && slices.Equal(a.Indices, b.Indices) && slices.Equal(a.Expanded, b.Expanded)
}

// placeIcon is how the builder packs candidate's icon from image, with the
// evaluated size the quad is scaled by per draw when it is packed at size one.
func (b *SceneBuilder) placeIcon(candidate *placement.Symbol, image sprite.Image) (iconQuad, float32, bool) {
	// Size, anchor origin and offset are all proportional to the icon size, so a
	// resident quad is packed at size one and scaled per draw.
	size := candidate.IconSize
	scale, resident := offsetScale(size)
	if resident = resident && b.resident; resident {
		size = 1
	}
	width, height := float64(image.Width)/image.PixelRatio*size, float64(image.Height)/image.PixelRatio*size
	x, y := placement.AnchoredOrigin(candidate.IconAnchor, width, height)
	return iconQuad{
		corners: [4]float64{x, y, x + width, y + height},
		offset:  geometry.Point{X: candidate.IconOffset.X * size, Y: candidate.IconOffset.Y * size},
		angle:   placement.RenderedSymbolAngle(candidate.IconLineAngle, candidate.IconRotate, candidate.IconViewportAligned),
		packed:  true,
	}, scale, resident
}

// placeText is how candidate's text quads are packed from layout, with the
// layout's scale as a per-draw factor for a unit mesh. It reports false when
// a unit mesh's scale can't travel per draw.
func placeText(candidate *placement.Symbol, layout *glyph.PreparedLayout) (textQuads, float32, bool) {
	quads := textQuads{
		layout: layout,
		offset: geometry.Point{X: candidate.TextOffset.X * candidate.TextSize, Y: candidate.TextOffset.Y * candidate.TextSize},
		angle:  placement.RenderedSymbolAngle(candidate.LineAngle, candidate.TextRotate, candidate.ViewportAligned),
		halo:   !(candidate.HaloWidth <= 0 || candidate.HaloColor.Alpha == 0),
	}
	if !layout.Unit {
		return quads, 0, true
	}
	scale, ok := offsetScale(layout.Scale)
	// Text offsets are in ems, so they scale with the glyph quads.
	quads.offset = geometry.Point{X: candidate.TextOffset.X * glyph.EmSize, Y: candidate.TextOffset.Y * glyph.EmSize}
	return quads, scale, ok
}

// quadsOf is what icon and text would pack item's quads from. Where packing
// fails, it fails whether or not the build borrows.
func (b *SceneBuilder) quadsOf(item *RenderSymbol, lookup SpriteLookup) symbolQuads {
	candidate := &item.Symbol
	quads := symbolQuads{order: candidate.Order, anchor: candidate.Anchor}
	if item.Accepted.Icon && candidate.IconName != "" && lookup != nil {
		if image, ok := lookup(candidate.IconName, candidate.IconColor, candidate.IconOpacity); ok {
			quads.icon, _, _ = b.placeIcon(candidate, image)
		}
	}
	if item.Accepted.Text && item.Layout != nil {
		quads.text, _, _ = placeText(candidate, item.Layout)
	}
	return quads
}

// planned is the plan entry of the symbol at index in its layer, candidate
// of the fragment, when it packs in SymbolMesh in a FragmentBuilder: the one
// this build records, or with BorrowSymbols the one it draws from. Nil
// otherwise.
func (b *SceneBuilder) planned(index, candidate int, kind scene.Kind, item RenderSymbol) *plannedSymbol {
	if candidate < 0 || !b.resident || b.class != symbolClass {
		return nil
	}
	if b.symbolPlan != nil {
		if candidate >= len(b.borrowedAt) || b.borrowedAt[candidate] < 0 {
			b.err = ErrPackingInput // not a symbol BorrowSymbols compared
			return nil
		}
		return &b.symbolPlan.symbols[b.borrowedAt[candidate]]
	}
	if kind == scene.Image {
		b.slots[index] = int32(len(b.planning))
		b.planning = append(b.planning, plannedSymbol{quads: symbolQuads{order: item.Symbol.Order, anchor: item.Symbol.Anchor}})
	}
	if b.slots[index] < 0 {
		b.err = ErrPackingInput // symbolAt changed the symbol between passes
		return nil
	}
	return &b.planning[b.slots[index]]
}

// packedRange is the range label packed last, from first of section.
func (b *SceneBuilder) packedRange(section scene.Layout, first int) symbolRange {
	target, _ := b.target()
	packed := symbolRange{first: uint32(first), count: uint32(target.count(section) - first), layout: section}
	if segments := target.topology(section).Segments; len(segments) > 0 {
		packed.base = uint32(segments[len(segments)-1].Base)
	}
	return packed
}

// drawPlanned draws a range of the borrowed SymbolMesh.
func (b *SceneBuilder) drawPlanned(planned symbolRange, material scene.Material) {
	if planned.count > 0 {
		b.appendDraw(scene.Draw{Mesh: SymbolMesh, First: planned.first, Count: planned.count, Material: material, Layout: planned.layout, Base: planned.base})
	}
}

func (b *SceneBuilder) symbolFormat() symbolFormat {
	return symbolFormat{indexed: b.indexed, packed: b.packedSymbols, short: b.short}
}

// BorrowSymbols publishes mesh, the SymbolMesh of an earlier build, as this
// build's when the symbols that pack in SymbolMesh pack the quads plan
// records, in the same order; their icons and text then draw from it
// instead of packing. It reports whether it borrowed. count and symbolAt are
// every symbol of the fragment, in the candidate order SymbolLayer packs
// them in, and lookup the sprites they pack with. Call after Split,
// ResidentSymbols, PackedSymbols and ShortIndices, before ReserveSymbols and
// packing; mesh must not be modified.
func (b *FragmentBuilder) BorrowSymbols(mesh scene.Mesh, plan *SymbolPlan, count int, symbolAt func(int) RenderSymbol, lookup SpriteLookup) bool {
	p := &b.packing
	if !p.ready() || plan == nil || mesh.ID != SymbolMesh || !p.resident || p.symbolPlan != nil || plan.format != p.symbolFormat() ||
		len(p.result.Draws) > 0 || p.mesh.Count()+p.dynamic.Count()+p.symbols.Count() > 0 ||
		count < 0 || count > placement.MaxSymbols || (count > 0 && symbolAt == nil) {
		return false
	}
	// This build's plan: its own quads, which hold its own layouts, in the
	// ranges of plan.
	borrowing := &SymbolPlan{format: plan.format, symbols: make([]plannedSymbol, len(plan.symbols))}
	at := make([]int32, count)
	next := 0
	for i := range count {
		item := symbolAt(i)
		at[i] = -1
		if item.Symbol.Spaced {
			continue
		}
		if next == len(plan.symbols) {
			return false
		}
		quads := p.quadsOf(&item, lookup)
		if !quads.same(plan.symbols[next].quads) {
			return false
		}
		borrowing.symbols[next] = plannedSymbol{quads: quads, icon: plan.symbols[next].icon, text: plan.symbols[next].text}
		at[i] = int32(next)
		next++
	}
	if next != len(plan.symbols) {
		return false
	}
	p.borrowedSymbols, p.symbolPlan, p.borrowedAt = &mesh, borrowing, at
	return true
}

// SymbolPlan returns what this build packed in SymbolMesh, or drew from a
// borrowed one, for a later build to borrow with BorrowSymbols. Nil without a
// SymbolMesh. Call after a successful Finish.
func (b *FragmentBuilder) SymbolPlan() *SymbolPlan {
	p := &b.packing
	if p.symbolPlan != nil {
		return p.symbolPlan
	}
	if !p.closed || p.err != nil || !p.resident {
		return nil
	}
	if !slices.ContainsFunc(p.result.Meshes, func(mesh scene.Mesh) bool { return mesh.ID == SymbolMesh }) {
		return nil
	}
	plan := &SymbolPlan{format: p.symbolFormat(), symbols: slices.Clone(p.planning)}
	if p.indexed {
		// Ranges count from their section until Finish places the sections'
		// indices in one buffer.
		for i := range plan.symbols {
			planned := &plan.symbols[i]
			planned.icon.first += p.symbolFirst[planned.icon.layout]
			planned.text.first += p.symbolFirst[planned.text.layout]
		}
	}
	return plan
}
