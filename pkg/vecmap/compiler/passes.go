package compiler

import (
	"math"
	"strconv"

	"github.com/rubiojr/whereami/pkg/vecmap/geometry"
	"github.com/rubiojr/whereami/pkg/vecmap/glyph"
	"github.com/rubiojr/whereami/pkg/vecmap/placement"
	"github.com/rubiojr/whereami/pkg/vecmap/scene"
	"github.com/rubiojr/whereami/pkg/vecmap/sprite"
	"github.com/rubiojr/whereami/pkg/vecmap/style"
	"github.com/rubiojr/whereami/pkg/vecmap/view"
)

// SpriteLookup supplies an already prepared immutable crop/tint image. Calls are
// synchronous; loading, caching and scheduling belong to the caller. False means
// unavailable, not a packing error. The image bytes may be retained by the scene.
type SpriteLookup func(name string, color style.Color, opacity float64) (sprite.Image, bool)

// Primitive selects solid/pattern material and tile clipping for retained geometry.
// Pattern phase uses the supplied canonical tile and world wrap; geometry stays
// tile-local. Missing patterns are skipped. Inputs follow CompileTile's contract.
func (b *SceneBuilder) Primitive(tile view.TileID, wrap int, primitive Primitive, lookup SpriteLookup) {
	b.primitive(tile, wrap, primitive, lookup)
}

func (b *SceneBuilder) primitive(tile view.TileID, wrap int, primitive Primitive, lookup SpriteLookup) [2]float64 {
	if !b.ready() {
		return [2]float64{}
	}
	var period [2]float64
	material := scene.Material{Color: PackedColor(primitive.Color)}
	if primitive.PatternName != "" {
		image, ok := b.sprite(lookup, primitive.PatternName, style.Color{Red: 255, Green: 255, Blue: 255, Alpha: 255}, 1)
		if !ok {
			if primitive.borrowed != 0 && b.err == nil && b.stablePlan != nil && primitive.StableRun > 0 &&
				primitive.StableRun <= len(b.stablePlan.runs) && b.stablePlan.runs[primitive.StableRun-1].drawn {
				b.err = ErrStableMismatch // the borrowed mesh holds geometry a missing sprite would leave out
			}
			return period
		}
		width, height := float64(image.Width)/image.PixelRatio*primitive.PatternScale, float64(image.Height)/image.PixelRatio*primitive.PatternScale
		period = [2]float64{width, height}
		x, y := view.PatternPhase(tile, wrap, width, height)
		material = scene.Material{Kind: scene.Pattern, Texture: b.Texture("pattern/"+primitive.PatternName, image.Width, image.Height, image.Pixels),
			Color: [4]float32{1, 1, 1, float32(primitive.Opacity)}, PatternSize: [2]float32{float32(width), float32(height)}, PatternPhase: [2]float32{float32(x), float32(y)}}
	}
	clip := [4]float32{0, 0, view.TileSize, view.TileSize}
	if primitive.borrowed != 0 {
		b.borrowDraw(primitive, material, clip)
		return period
	}
	if primitive.Dynamic {
		b.class = dynamicClass
	}
	start := len(b.result.Draws)
	if primitive.Hidden {
		b.breakDraw = true // its draws, which go, can't merge with one that stays
	}
	if primitive.Distances != nil {
		b.Dashed(primitive.Mesh, primitive.Directions, primitive.Distances, primitive.HalfWidth, primitive.DashUnit, primitive.Dashes, material, clip)
	} else if primitive.Directions != nil {
		b.Extruded(primitive.Mesh, primitive.Directions, primitive.HalfWidth, material, clip)
	} else {
		b.Geometry(primitive.Mesh, material, clip)
	}
	if primitive.Hidden && b.err == nil {
		b.hidden = append(b.hidden, b.result.Draws[start:]...)
		b.result.Draws = b.result.Draws[:start]
	}
	b.class = stableClass
	return period
}

// RenderSymbol pairs evaluated paint with caller-owned collision acceptance and
// an optional prepared text mesh. Layout meshes must match the builder's output
// mode and have complete atlas coverage. The value borrows immutable layout data.
type RenderSymbol struct {
	Symbol   placement.Symbol
	Accepted placement.Accepted
	Layout   *glyph.PreparedLayout
}

// SymbolLayer emits icons, then all text halos, then all text fills. symbolAt must
// return the same immutable one-layer sequence on each of three traversals.
// Count includes rejected symbols and is capped at placement.MaxSymbols before
// preparation. Accessor work is caller-owned; zero count needs no accessor.
// No candidate/conversion slice is allocated. Return value counts accepted text
// fill labels, and is meaningful only if Finish succeeds. Errors latch on the
// builder; callers still use Finish for atomic scene publication.
func (b *SceneBuilder) SymbolLayer(count int, symbolAt func(int) RenderSymbol, atlas uint64, lookup SpriteLookup) int {
	return b.symbolLayer(count, symbolAt, func(index int, kind scene.Kind, item RenderSymbol) bool {
		return b.symbolPass(index, -1, kind, item, atlas, lookup)
	})
}

// textRange is where a label's text quads were packed. A text fill has the
// halo's geometry, so it draws the halo's quads with its own material instead
// of packing a copy. A label's quads are one append, so they lie in one
// segment with ShortIndices.
type textRange struct {
	mesh               uint64
	layout             scene.Layout
	first, count, base int
}

func (b *SceneBuilder) symbolLayer(count int, symbolAt func(int) RenderSymbol, emit func(int, scene.Kind, RenderSymbol) bool) int {
	if !b.ready() {
		return 0
	}
	if count < 0 || (count > 0 && symbolAt == nil) {
		b.err = ErrPackingInput
		return 0
	}
	if count > placement.MaxSymbols {
		b.err = geometry.ErrGeometryLimit
		return 0
	}
	if cap(b.halos) < count {
		b.halos = make([]textRange, count)
		b.slots = make([]int32, count)
	} else {
		b.halos = b.halos[:count]
		clear(b.halos)
		b.slots = b.slots[:count]
	}
	for i := range b.slots {
		b.slots[i] = -1
	}
	labels := 0
	for _, kind := range [...]scene.Kind{scene.Image, scene.SDFHalo, scene.SDFFill} {
		for index := range count {
			if emit(index, kind, symbolAt(index)) {
				labels++
			}
			if b.err != nil {
				return labels
			}
		}
	}
	return labels
}

// reserveSymbols makes room for the quads symbolLayer packs for these symbols:
// one copy of each text, which a halo and its fill share. A missing sprite only
// leaves room unused until Finish. Symbols drawn from a borrowed SymbolMesh
// pack none.
func (b *SceneBuilder) reserveSymbols(count int, symbolAt func(int) RenderSymbol) {
	if b.err != nil || b.closed || symbolAt == nil {
		return
	}
	// Vertices and indices of symbols that pack in SymbolMesh, and of spaced
	// ones.
	var room [2][2]int
	for index := range count {
		item := symbolAt(index)
		spaced := 0
		if item.Symbol.Spaced {
			spaced = 1
		} else if b.borrowedSymbols != nil {
			continue
		}
		vertices, indices := &room[spaced][0], &room[spaced][1]
		if item.Accepted.Icon && item.Symbol.IconName != "" {
			// One indexed quad; an expanded builder packs its two triangles.
			if b.indexed {
				*vertices, *indices = *vertices+4, *indices+6
			} else {
				*vertices += 6
			}
		}
		if !item.Accepted.Text || item.Layout == nil {
			continue
		}
		if b.indexed {
			*vertices += len(item.Layout.Vertices)
			*indices += len(item.Layout.Indices)
		} else {
			*vertices += len(item.Layout.Expanded) / 4
		}
	}
	if b.resident && b.borrowedSymbols == nil && cap(b.planning) == 0 {
		b.planning = make([]plannedSymbol, 0, count)
	}
	var targets [2]*sections
	class := b.class
	for spaced, class := range [...]meshClass{symbolClass, dynamicClass} {
		b.class = class
		targets[spaced], _ = b.target()
	}
	b.class = class
	if targets[0] == targets[1] {
		// Room is reserved once per mesh.
		room[0][0], room[0][1], room[1] = room[0][0]+room[1][0], room[0][1]+room[1][1], [2]int{}
	}
	for spaced, target := range targets {
		if room[spaced][0] == 0 {
			continue
		}
		if b.packedSymbols {
			target.packedSymbols.Reserve(room[spaced][0], room[spaced][1])
		} else {
			target.full.Reserve(room[spaced][0], room[spaced][1])
		}
	}
}

// symbolPass packs one pass of the symbol at index in its layer, candidate
// of a FragmentBuilder's fragment or -1.
func (b *SceneBuilder) symbolPass(index, candidate int, kind scene.Kind, item RenderSymbol, atlas uint64, lookup SpriteLookup) bool {
	b.class = symbolClass
	if item.Symbol.Spaced {
		b.class = dynamicClass // its anchors move with the style zoom
	}
	defer func() { b.class = stableClass }()
	planned := b.planned(index, candidate, kind, item)
	if kind == scene.Image {
		if item.Accepted.Icon && item.Symbol.IconName != "" {
			b.icon(item.Symbol, lookup, planned)
		}
	} else if item.Accepted.Text && item.Layout != nil {
		return b.text(index, item.Symbol, item.Layout, atlas, kind, planned) && kind == scene.SDFFill
	}
	return false
}

func (b *SceneBuilder) sprite(lookup SpriteLookup, name string, color style.Color, opacity float64) (sprite.Image, bool) {
	if lookup == nil {
		return sprite.Image{}, false
	}
	image, ok := lookup(name, color, opacity)
	if !ok {
		return sprite.Image{}, false
	}
	if !validRatio(image.PixelRatio) {
		b.err = ErrPackingInput
		return sprite.Image{}, false
	}
	return image, true
}

func validRatio(ratio float64) bool { return ratio > 0 && !math.IsInf(ratio, 0) }

// iconKey writes the texture key of candidate's icon image, its name, tint
// and opacity as fmt's "icon/%s/%v/%g" would, into a buffer it reuses.
func (b *SceneBuilder) iconKey(candidate *placement.Symbol) []byte {
	key := append(b.key[:0], "icon/"...)
	key = append(key, candidate.IconName...)
	key = append(key, "/{"...)
	color := candidate.IconColor
	for i, channel := range [...]int{color.Red, color.Green, color.Blue, color.Alpha} {
		if i > 0 {
			key = append(key, ' ')
		}
		key = strconv.AppendInt(key, int64(channel), 10)
	}
	key = append(key, "}/"...)
	key = strconv.AppendFloat(key, candidate.IconOpacity, 'g', -1, 64)
	b.key = key
	return key
}

// icon packs candidate's icon, or with a borrowed SymbolMesh draws the quad
// planned records. Planning, it records the quad.
func (b *SceneBuilder) icon(candidate placement.Symbol, lookup SpriteLookup, planned *plannedSymbol) {
	image, ok := b.sprite(lookup, candidate.IconName, candidate.IconColor, candidate.IconOpacity)
	if !ok {
		return
	}
	quad, scale, resident := b.placeIcon(&candidate, image)
	texture := b.keyedTexture(b.iconKey(&candidate), image.Width, image.Height, image.Pixels)
	material := scene.Material{Kind: scene.Image, Texture: texture, Color: [4]float32{1, 1, 1, 1}, MapAligned: !candidate.IconViewportAligned}
	if resident {
		material.OffsetScale = scale
	}
	if planned != nil && b.symbolPlan != nil {
		b.drawPlanned(planned.icon, material)
		return
	}
	corners := geometry.TextQuad(quad.corners[0], quad.corners[1], quad.corners[2], quad.corners[3], 0, 0, 1, 1)
	section, first := b.indexedText(candidate.Anchor, corners[:], []uint32{0, 1, 2, 0, 2, 3}, quad.offset, quad.angle, material)
	if planned != nil && b.err == nil {
		planned.quads.icon, planned.icon = quad, b.packedRange(section, first)
	}
}

// text packs one pass of candidate's text, or with a borrowed SymbolMesh
// draws the quads planned records. A fill draws its halo's quads. Planning,
// it records the quads where it packs them.
func (b *SceneBuilder) text(index int, candidate placement.Symbol, layout *glyph.PreparedLayout, atlas uint64, kind scene.Kind, planned *plannedSymbol) bool {
	quads, scale, ok := placeText(&candidate, layout)
	color := candidate.TextColor
	if kind == scene.SDFHalo {
		if !quads.halo {
			return false
		}
		color = candidate.HaloColor
	}
	if !ok {
		b.err = ErrPackingInput
		return false
	}
	material := scene.Material{Kind: kind, Texture: atlas, Color: PackedColor(color), FontScale: float32(layout.Scale), HaloWidth: float32(candidate.HaloWidth), HaloBlur: float32(candidate.HaloBlur), MapAligned: !candidate.ViewportAligned}
	if layout.Unit {
		material.OffsetScale = scale
	}
	if halo := b.halos[index]; kind == scene.SDFFill && halo.count > 0 {
		b.appendDraw(scene.Draw{Mesh: halo.mesh, First: uint32(halo.first), Count: uint32(halo.count), Material: material, Layout: halo.layout, Base: uint32(halo.base)})
		return true
	}
	if planned != nil && b.symbolPlan != nil {
		b.drawPlanned(planned.text, material)
		return true
	}
	var section scene.Layout
	var first int
	if b.indexed {
		section, first = b.indexedText(candidate.Anchor, layout.Vertices, layout.Indices, quads.offset, quads.angle, material)
	} else {
		section, first = b.expandedText(candidate.Anchor, layout.Expanded, quads.offset, quads.angle, material)
	}
	if b.err != nil {
		return true
	}
	packed := b.packedRange(section, first)
	if kind == scene.SDFHalo {
		_, id := b.target()
		b.halos[index] = textRange{mesh: id, layout: section, first: first, count: int(packed.count), base: int(packed.base)}
	}
	if planned != nil {
		planned.quads.text, planned.text = quads, packed
	}
	return true
}
