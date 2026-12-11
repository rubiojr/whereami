package tiles

import (
	"cmp"
	"errors"
	"iter"
	"math"
	"slices"
	"sort"
	"sync/atomic"

	"github.com/rubiojr/whereami/pkg/vecmap/compiler"
	"github.com/rubiojr/whereami/pkg/vecmap/glyph"
	"github.com/rubiojr/whereami/pkg/vecmap/mvt"
	"github.com/rubiojr/whereami/pkg/vecmap/placement"
	"github.com/rubiojr/whereami/pkg/vecmap/scene"
	"github.com/rubiojr/whereami/pkg/vecmap/sprite"
	"github.com/rubiojr/whereami/pkg/vecmap/style"
	"github.com/rubiojr/whereami/pkg/vecmap/view"
)

const MaxStyleLayers = 1024

// PrepareOptions fixes the tile's source identity, evaluated style zoom and output
// topology. Zero limits select existing compiler/placement ceilings; positive
// values may lower them. Source zoom is <=14; evaluated zoom is finite in [0,20].
// Reprepare on style-zoom changes; changing the view transform alone does not
// reevaluate line widths, style visibility or symbol paint.
type PrepareOptions struct {
	Tile                          view.TileID
	Zoom                          float64
	Indexed                       bool
	TriangleLimit, CandidateLimit int
	ElementLimit, DrawLimit       int
	// Coarser is the number of zoom levels the tile and the style zoom lie below
	// the camera zoom the tile is drawn at, at most view.MaxCoarser. Zero draws a
	// tile view.TileSize units wide at its own zoom. One draws it twice as wide,
	// as MapLibre does, so a view needs fewer tiles and the style is evaluated
	// one zoom lower. Pair it with view.VisibleTileCoverAt and view.StyleZoomAt.
	// Zoom stays the evaluated style zoom; pixel widths, pattern sizes and
	// symbol spacing are converted to tile units at Zoom plus Coarser.
	Coarser int
	// ResidentGeometry keeps geometry that does not depend on the evaluated zoom
	// byte-identical across style-zoom changes. Undashed, unoffset lines and fill
	// outlines are packed as width-independent extrusions whose half width is a
	// per-draw value, and the fragment is split into compiler.StableMesh (fills,
	// patterns, extruded lines) and compiler.DynamicMesh (dashed or offset lines,
	// symbols). A retained store can then keep the stable mesh resident while only
	// draws and the dynamic mesh change. The backend must scale map-aligned
	// offsets by Material.OffsetScale. False preserves the single-mesh output.
	ResidentGeometry bool
	// ResidentSymbols keeps icon and text quads byte-identical across style-zoom
	// changes that leave symbol layout alone. Quads are packed at a base size in
	// compiler.SymbolMesh and the evaluated icon or text size is a per-draw
	// Material.OffsetScale. Candidates, text bounds and collision input are
	// unchanged. Anchors, texts, rotation and em-relative layout still follow the
	// style zoom, so a layout change replaces the symbol mesh. Labels spaced along
	// lines move at every style zoom, so they pack with the zoom-dependent
	// geometry (compiler.DynamicMesh with ResidentGeometry). With
	// ResidentGeometry, PrepareSourceReusing borrows its base's symbol mesh when
	// its quads come out the same. The backend must scale vertex offsets by
	// OffsetScale. False preserves the existing output.
	ResidentSymbols bool
	// ResidentDashes keeps butt-capped, unoffset dashed lines with at most four
	// dash entries byte-identical across style-zoom changes. They are packed as
	// one width-independent quad per path segment with the distance along the
	// path in vertex U; the width and the dash pattern travel on scene.Dashed
	// draws. With ResidentGeometry they join compiler.StableMesh. Other dashed
	// lines stay baked. The backend must implement scene.Dashed. False preserves
	// the existing output.
	ResidentDashes bool
	// CompactVertices packs fills and patterns as scene.PositionVertex and
	// extruded lines as scene.OffsetVertex, in sections of the same meshes.
	// Vertices lose only attributes that are zero, so the rendered output does
	// not change, and a dense tile keeps about a quarter less vertex storage.
	// The backend must implement scene.Draw.Layout. False preserves the
	// existing output.
	CompactVertices bool
	// PackedVertices packs fills, patterns, extruded and dashed lines with
	// int16 positions and directions, half the bytes of float32
	// (compiler.SceneBuilder.PackedVertices). MVT positions are exact and
	// directions within 1/8192; geometry outside the packed range keeps float
	// vertices. The backend must implement the packed layouts.
	PackedVertices bool
	// PackedSymbols packs icon and text quads with int16 anchors and pixel
	// offsets and uint16 texture coordinates, half the bytes of float32
	// (compiler.SceneBuilder.PackedSymbols). Anchors are within 1/128 tile
	// unit, offsets within 1/64 pixel; a label outside the packed range keeps
	// float vertices. The backend must implement the packed layouts.
	PackedSymbols bool
	// ShortIndices packs uint16 indices, half the bytes of uint32, in segments
	// of at most 65,536 vertices that draws name in scene.Draw.Base
	// (compiler.SceneBuilder.ShortIndices). Triangles are unchanged, so the
	// rendered output is too. It needs Indexed. The backend must implement
	// scene.Mesh.ShortIndices and Draw.Base.
	ShortIndices bool
}

// Prepared owns reusable primitives and evaluated candidates, not source features
// or style maps. It is immutable after Prepare. Build can be repeated for new
// immutable asset snapshots without decoding or tessellating again. Concurrent
// Builds require concurrency-safe asset callbacks and caller-owned job budgets.
type Prepared struct {
	options    PrepareOptions
	orders     []int
	primitives []compiler.Primitive
	symbols    []placement.Symbol
	limits     []mvt.LayerLimits
	valid      bool
	// With ResidentGeometry: the plan of the stable batches, and the
	// preparation's identity, which builds give their fragments.
	plan   *compiler.StablePlan
	origin stableOrigin
	// base is the fragment a borrowing preparation draws its StableMesh
	// from, and source what a build prepares in full if borrowing fails.
	base   *StableBase
	source *Source
	// lastText is the text of the base's build, which builds lay out again
	// only where it differs, and lastSymbols its SymbolMesh, which builds
	// borrow if their symbols pack the same quads.
	lastText    *laidText
	lastSymbols *symbolBase
}

// Assets supplies already decoded immutable font maps (which may merge multiple
// glyph ranges) and synchronous sprite readiness/lookups. Callbacks must not do
// I/O or mutate assets. Nil callbacks mean unavailable. FallbackEligible is an
// optional collision-readiness predicate for non-SDF text; it does not draw native
// fallback. Passing glyph.LegacyFallbackEligible preserves the fixture's policy.
type Assets struct {
	Fonts            map[string]map[uint32]glyph.Glyph
	Sprite           compiler.SpriteLookup
	SpriteEntry      func(string) (sprite.Entry, bool)
	FallbackEligible func(string) bool
}

type BuildResult struct {
	Fragment     *Fragment
	MissingFonts []string
	Limits       []mvt.LayerLimits
	// Borrowed reports that the fragment's StableMesh is the one a
	// PrepareSourceReusing preparation borrowed, not a new one.
	Borrowed bool
}

// Source is a decoded tile: features with triangulated fills, independent of
// style and style zoom. It is immutable, so concurrent preparations may share
// it, and preparing it at another style zoom skips decoding and triangulation.
type Source struct {
	tile    *mvt.Tile
	indexed bool
	id      uint64 // unique per decode, so a StableBase names its source without retaining it
}

var sources atomic.Uint64

// Decode decodes bounded MVT input for PrepareSource. indexed must match the
// PrepareOptions.Indexed of every preparation that uses the source.
func Decode(data []byte, indexed bool) (*Source, error) {
	tile, err := mvt.DecodeTile(data, indexed)
	if err != nil {
		return nil, err
	}
	return &Source{tile: tile, indexed: indexed, id: sources.Add(1)}, nil
}

// stableOrigin is what a fragment's StableMesh was prepared from.
type stableOrigin struct {
	plan    *compiler.StablePlan
	source  uint64
	layers  []style.CompiledLayer
	options PrepareOptions // without Zoom
	text    *laidText      // what the build laid out
	// zoom is the style zoom of the preparation, and symbols the fragment's,
	// whose candidates are all those of the symbol layers in complete.
	zoom     float64
	symbols  []Symbol
	complete []int // orders
	// symbolPlan is what the build packed in its SymbolMesh.
	symbolPlan *compiler.SymbolPlan
}

// symbolBase is a fragment's SymbolMesh and what it was packed from.
type symbolBase struct {
	mesh scene.Mesh
	plan *compiler.SymbolPlan
}

// StableBase is a built fragment's StableMesh with the plan and inputs it was
// prepared from; see PrepareSourceReusing. The zero value borrows nothing. It
// holds the buffers of the mesh and of its SymbolMesh, and the fragment's
// text and candidates, not the rest of the fragment.
type StableBase struct {
	mesh    scene.Mesh
	symbols *symbolBase
	origin  stableOrigin
}

// StableBase returns what PrepareSourceReusing needs to borrow f's
// StableMesh: zero unless f was built with ResidentGeometry and has one.
func (f *Fragment) StableBase() StableBase {
	if f == nil || f.Scene == nil || f.stable.plan == nil {
		return StableBase{}
	}
	var base StableBase
	for _, mesh := range f.Scene.Meshes {
		switch {
		case mesh.ID == compiler.StableMesh:
			base = StableBase{mesh: mesh, origin: f.stable}
		case mesh.ID == compiler.SymbolMesh && f.stable.symbolPlan != nil:
			base.symbols = &symbolBase{mesh: mesh, plan: f.stable.symbolPlan}
		}
	}
	if base.origin.plan == nil {
		return StableBase{}
	}
	return base
}

// Valid reports whether b has a StableMesh to borrow.
func (b StableBase) Valid() bool { return b.origin.plan != nil }

// matches reports whether a preparation borrowing b would differ from b's
// only in its style zoom.
func (b StableBase) matches(source *Source, layers []style.CompiledLayer, options PrepareOptions) bool {
	options.Zoom = 0
	return b.Valid() && source != nil && source.id == b.origin.source && options == b.origin.options && options.ResidentGeometry &&
		len(layers) == len(b.origin.layers) && (len(layers) == 0 || &layers[0] == &b.origin.layers[0])
}

// Prepare decodes bounded MVT input and compiles caller-supplied style layers using
// the existing geometry/candidate algorithms. Layers must have strictly increasing
// nonnegative Order values (as produced by style.Compile). Styles are trusted,
// bounded application data; expression width/work remains caller-owned. Every
// failure returns nil, including failures after earlier successful layer emissions.
func Prepare(data []byte, layers []style.CompiledLayer, options PrepareOptions) (*Prepared, error) {
	if err := options.validate(layers); err != nil {
		return nil, err
	}
	source, err := Decode(data, options.Indexed)
	if err != nil {
		return nil, err
	}
	return PrepareSource(source, layers, options)
}

// PrepareSource is Prepare for an already decoded tile, with identical output.
func PrepareSource(source *Source, layers []style.CompiledLayer, options PrepareOptions) (*Prepared, error) {
	var planner *compiler.StablePlanner
	if options.ResidentGeometry {
		planner = compiler.NewStablePlanner(nil)
	}
	return prepareSource(source, layers, options, planner, nil)
}

// PrepareSourceReusing is PrepareSource, with identical output, that borrows
// base's StableMesh when base was prepared from the same source, layers and
// options except the style zoom, and every stable batch (fills, patterns,
// extruded and shader-dashed lines) comes out the same at the new zoom. It
// then evaluates the style but doesn't tessellate or pack those batches. If
// they differ it prepares in full, and a build that finds a pattern sprite
// newly present or missing prepares in full again. Either way it takes the
// label candidates of a layer from base's where they follow from them; see
// placement.NewRezoom. Its builds borrow base's symbol mesh when their
// symbols pack the same quads. base's meshes must stay unmodified.
func PrepareSourceReusing(source *Source, layers []style.CompiledLayer, options PrepareOptions, base StableBase) (*Prepared, error) {
	p, err := prepareReusing(source, layers, options, base)
	if p != nil {
		// Neither depends on source or layers: quads are compared.
		p.lastText, p.lastSymbols = base.origin.text, base.symbols
	}
	return p, err
}

func prepareReusing(source *Source, layers []style.CompiledLayer, options PrepareOptions, base StableBase) (*Prepared, error) {
	if !base.matches(source, layers, options) {
		return PrepareSource(source, layers, options)
	}
	p, err := prepareSource(source, layers, options, compiler.NewStablePlanner(base.origin.plan), &base.origin)
	if err != nil {
		// A different batch, or an error the full path reports.
		return prepareSource(source, layers, options, compiler.NewStablePlanner(nil), &base.origin)
	}
	p.base, p.source = &base, source
	return p, nil
}

// Borrowed reports whether builds of p borrow a StableMesh, unless they find
// a pattern sprite newly present or missing; see BuildResult.Borrowed.
func (p *Prepared) Borrowed() bool { return p != nil && p.base != nil }

// prepareSource prepares source, taking the candidates of symbol layers from
// those of last, prepared from the same source and layers, where they follow
// from them.
func prepareSource(source *Source, layers []style.CompiledLayer, options PrepareOptions, planner *compiler.StablePlanner, last *stableOrigin) (*Prepared, error) {
	requested := options // before defaults, as callers pass them again
	if err := options.validate(layers); err != nil {
		return nil, err
	}
	if source == nil || source.indexed != options.Indexed {
		return nil, ErrInput
	}
	if options.CandidateLimit == 0 {
		options.CandidateLimit = placement.MaxSymbols
	}
	tile := source.tile
	p := &Prepared{options: options, limits: tile.Limits, orders: make([]int, len(layers))}
	var symbolLayers []style.CompiledLayer
	for i, layer := range layers {
		p.orders[i] = layer.Order
	}
	layerOptions := compiler.LayerOptions{
		SourceZoom: int(options.Tile.Z), Zoom: options.Zoom, Indexed: options.Indexed, TriangleLimit: options.TriangleLimit,
		ExtrudeLines: options.ResidentGeometry, ShaderDashes: options.ResidentDashes, Coarser: options.Coarser,
	}
	if planner != nil {
		// Lines that show at another style zoom the tile is drawn at pack
		// hidden, so a preparation at that zoom borrows the stable mesh.
		lowest, highest := view.TileStyleZooms(options.Tile.Z, options.Coarser)
		layerOptions.PlanZooms = [2]float64{lowest, highest}
	}
	err := compiler.CompileTilePlanned(layers, tile.Layers, layerOptions, planner, func(primitive compiler.Primitive) error {
		p.primitives = append(p.primitives, primitive)
		return nil
	}, func(layer style.CompiledLayer) error {
		symbolLayers = append(symbolLayers, layer)
		return nil
	})
	if err == nil {
		err = p.prepareSymbols(tile, symbolLayers, last)
	}
	if err != nil {
		return nil, err
	}
	if planner != nil {
		p.plan = planner.Plan()
		p.origin = stableOrigin{source: source.id, layers: layers, options: requested, zoom: options.Zoom, complete: p.origin.complete}
		p.origin.options.Zoom = 0
	}
	p.valid = true
	return p, nil
}

func (o PrepareOptions) validate(layers []style.CompiledLayer) error {
	if !validTile(o.Tile) || math.IsNaN(o.Zoom) || o.Zoom < 0 || o.Zoom > 20 || o.Coarser < 0 || o.Coarser > view.MaxCoarser || o.ShortIndices && !o.Indexed {
		return ErrInput
	}
	if len(layers) > MaxStyleLayers {
		return ErrLimit
	}
	for i, layer := range layers {
		if layer.Order < 0 || (i > 0 && layer.Order <= layers[i-1].Order) {
			return ErrInput
		}
	}
	for _, limit := range [][2]int{{o.TriangleLimit, compiler.MaxTriangles}, {o.CandidateLimit, placement.MaxSymbols}, {o.ElementLimit, compiler.MaxSceneElements}, {o.DrawLimit, compiler.MaxFragmentDraws}} {
		if limit[0] < 0 || limit[0] > limit[1] {
			return ErrLimit
		}
	}
	return nil
}

// prepareSymbols evaluates the label candidates of symbol layers. Past
// CandidateLimit, the largest layers lose candidates: every layer keeps its
// own up to a common cap, which the limit sets. A layer that holds thousands
// mostly loses them to collisions anyway, and a few labels of another layer
// keep their place. Within a layer, it keeps those placement accepts first.
// Layers are evaluated from the last, which placement accepts first, up to
// twice the limit; earlier ones are left out. A layer that loses candidates
// is recorded in Limits under its ID, with how many of those evaluated it
// lost: one layer's evaluation also stops at placement.MaxSymbols. A layer
// whose candidates follow from all of last's (see placement.NewRezoom) takes
// them from there.
func (p *Prepared) prepareSymbols(tile *mvt.Tile, layers []style.CompiledLayer, last *stableOrigin) error {
	limit := p.options.CandidateLimit
	byLayer := make([][]placement.Symbol, len(layers))
	stopped := make([]bool, len(layers)) // evaluation stopped at MaxSymbols
	counts := make([]int, len(layers))
	first, evaluated := 0, 0
	for i := len(layers) - 1; i >= 0; i-- {
		if evaluated >= 2*limit {
			first = i + 1
			break
		}
		layer := layers[i]
		if candidates, ok := last.candidates(layer, p.options.Zoom); ok {
			byLayer[i], counts[i] = candidates, len(candidates)
			evaluated += counts[i]
			continue
		}
		err := placement.PrepareSymbols(tile.Layers[layer.SourceLayer], layer,
			placement.SymbolOptions{SourceZoom: p.options.Tile.Z, Zoom: p.options.Zoom, Coarser: p.options.Coarser, Limit: placement.MaxSymbols},
			func(symbol placement.Symbol) error { byLayer[i] = append(byLayer[i], symbol); return nil })
		stopped[i] = errors.Is(err, placement.ErrSymbolLimit)
		if err != nil && !stopped[i] {
			return err
		}
		counts[i] = len(byLayer[i])
		evaluated += counts[i]
	}
	shares := fairShares(counts[first:], limit)
	total := 0
	for i, layer := range layers {
		if i < first {
			p.limits = append(slices.Clip(p.limits), mvt.LayerLimits{Name: layer.ID, LimitSummary: mvt.LimitSummary{LastFeatureIndex: -1, Last: placement.ErrSymbolLimit}})
			continue
		}
		if share := shares[i-first]; share < counts[i] || stopped[i] {
			if share < counts[i] {
				byLayer[i] = firstAccepted(byLayer[i], share)
			}
			p.limits = append(slices.Clip(p.limits), mvt.LayerLimits{Name: layer.ID, LimitSummary: mvt.LimitSummary{
				Skipped: counts[i] - share, LastFeatureIndex: -1, Last: placement.ErrSymbolLimit}})
		} else {
			p.origin.complete = append(p.origin.complete, layer.Order)
		}
		total += len(byLayer[i])
	}
	p.symbols = make([]placement.Symbol, 0, total)
	for _, candidates := range byLayer {
		p.symbols = append(p.symbols, candidates...)
	}
	return nil
}

// candidates returns the candidates of layer at zoom, from those o's
// preparation evaluated for it, if they follow from them.
func (o *stableOrigin) candidates(layer style.CompiledLayer, zoom float64) ([]placement.Symbol, bool) {
	if o == nil || !slices.Contains(o.complete, layer.Order) {
		return nil, false
	}
	rezoom, ok := placement.NewRezoom(layer, o.zoom, zoom)
	if !ok {
		return nil, false
	}
	first := sort.Search(len(o.symbols), func(i int) bool { return o.symbols[i].Candidate.Order >= layer.Order })
	end := sort.Search(len(o.symbols), func(i int) bool { return o.symbols[i].Candidate.Order > layer.Order })
	candidates := make([]placement.Symbol, end-first)
	for i, symbol := range o.symbols[first:end] {
		candidates[i] = symbol.Candidate
		rezoom.Apply(&candidates[i])
	}
	return candidates, true
}

// fairShares divides limit among layers with counts candidates: each keeps
// its own up to a common cap. The slots the cap leaves over go to the last
// of the layers it cuts, which placement accepts first.
func fairShares(counts []int, limit int) []int {
	shares := slices.Clone(counts)
	sorted := slices.Clone(counts)
	slices.Sort(sorted)
	remaining, left := limit, len(sorted)
	for _, n := range sorted {
		if n*left > remaining {
			break
		}
		remaining -= n
		left--
	}
	if left == 0 {
		return shares // everything fits
	}
	capped, extra := remaining/left, remaining%left
	for i := len(shares) - 1; i >= 0; i-- {
		if shares[i] > capped {
			shares[i] = capped
			if extra > 0 {
				shares[i]++
				extra--
			}
		}
	}
	return shares
}

// firstAccepted returns the n of a layer's candidates that placement would
// accept first, by ascending sort key then input order, in input order.
func firstAccepted(candidates []placement.Symbol, n int) []placement.Symbol {
	order := make([]int, len(candidates))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(candidates[a].SortKey, candidates[b].SortKey) })
	order = order[:n]
	slices.Sort(order)
	kept := make([]placement.Symbol, n)
	for j, i := range order {
		kept[j] = candidates[i]
	}
	return kept
}

// TextRequests exposes immutable text/font/options with original candidate keys.
// A loader can discover font stacks and Unicode ranges without retaining source
// features or invoking Build. Iteration must not mutate Prepared's reachable data.
func (p *Prepared) TextRequests() iter.Seq2[int, compiler.TextRequest] {
	return compiler.SymbolTextRequests(p.symbols)
}

// Limits returns owned metadata describing MVT resource degradation during Prepare.
func (p *Prepared) Limits() []mvt.LayerLimits { return slices.Clone(p.limits) }

// Build packs every potentially drawable candidate before camera-dependent
// placement. Text uses the shared SDF-only completeness/atlas policy. Metric-ready
// layouts remain available to collision even if atlas coverage omits their meshes.
// Output owns packed geometry/metadata and converted glyph RGBA, borrowing sprite
// pixels. It does not retain asset maps. Errors return nil without altering p or
// previously built fragments. Empty output is a valid ready blank tile.
func (p *Prepared) Build(assets Assets) (*BuildResult, error) {
	return p.build(assets, 0)
}

// BuildOwned retains the same geometry, provenance and placement metrics as Build,
// but owns compact sprite pixel buffers instead of borrowing asset backing. Glyph
// atlas RGBA is already owned and is not copied again. maximumTextureBytes bounds
// aggregate output RGBA before sprite copies (positive, at most 1 GiB). This lets
// producers drop obsolete asset snapshots while retaining immutable fragments.
func (p *Prepared) BuildOwned(assets Assets, maximumTextureBytes uint64) (*BuildResult, error) {
	if maximumTextureBytes == 0 || maximumTextureBytes > 1<<30 {
		return nil, ErrLimit
	}
	return p.build(assets, maximumTextureBytes)
}

func (p *Prepared) build(assets Assets, maximumTextureBytes uint64) (*BuildResult, error) {
	if p == nil || !p.valid {
		return nil, ErrInput
	}
	layouts, renderable, atlas, missing, text, err := p.text(assets, p.lastText)
	if err != nil {
		return nil, err
	}
	packing := compiler.NewFragmentBuilder(p.options.Indexed, p.options.ElementLimit, p.options.DrawLimit)
	if p.options.ResidentGeometry {
		packing.Split()
	}
	if p.options.ResidentSymbols {
		packing.ResidentSymbols()
	}
	if p.options.CompactVertices {
		packing.CompactVertices()
	}
	if p.options.PackedVertices {
		packing.PackedVertices()
	}
	if p.options.PackedSymbols {
		packing.PackedSymbols()
	}
	if p.options.ShortIndices {
		packing.ShortIndices()
	}
	if p.base != nil {
		packing.Borrow(p.base.mesh, p.base.origin.plan)
	}
	symbolAt := func(i int) compiler.RenderSymbol { return p.renderSymbol(i, renderable) }
	if p.lastSymbols != nil {
		packing.BorrowSymbols(p.lastSymbols.mesh, p.lastSymbols.plan, len(p.symbols), symbolAt, assets.Sprite)
	}
	var atlasID uint64
	if len(renderable) > 0 {
		atlasID = packing.GlyphAtlas(atlas)
	}
	packing.Reserve(p.primitives)
	packing.ReserveSymbols(len(p.symbols), symbolAt)
	p.pack(packing, renderable, atlasID, assets.Sprite)
	packed, sources, err := packing.Finish()
	if errors.Is(err, compiler.ErrStableMismatch) && p.base != nil {
		options := p.origin.options // as the caller passed them
		options.Zoom = p.options.Zoom
		full, err := PrepareSource(p.source, p.origin.layers, options)
		if err != nil {
			return nil, err
		}
		full.lastText, full.lastSymbols = text, p.lastSymbols // the same candidates
		return full.build(assets, maximumTextureBytes)
	}
	if err != nil {
		return nil, err
	}
	if maximumTextureBytes != 0 {
		var bytes uint64
		for _, texture := range packed.Textures {
			if uint64(len(texture.RGBA)) > maximumTextureBytes-bytes {
				return nil, ErrLimit
			}
			bytes += uint64(len(texture.RGBA))
		}
		for i, texture := range packed.Textures {
			if texture.ID != atlasID {
				pixels := make([]byte, len(texture.RGBA))
				copy(pixels, texture.RGBA)
				packed.Textures[i].RGBA = pixels
			}
		}
	}
	fragment := &Fragment{Scene: packed, Draws: sources, Symbols: p.metrics(layouts, assets)}
	if p.plan != nil {
		fragment.stable = p.origin
		fragment.stable.plan = packing.StablePlan(p.plan)
		fragment.stable.text = text
		fragment.stable.symbols = fragment.Symbols
		if text != nil || len(renderable) == 0 {
			// Its layouts are the text's.
			fragment.stable.symbolPlan = packing.SymbolPlan()
		}
	}
	return &BuildResult{Fragment: fragment, MissingFonts: missing, Limits: p.Limits(), Borrowed: p.base != nil}, nil
}

func (p *Prepared) pack(b *compiler.FragmentBuilder, layouts map[int]*glyph.PreparedLayout, atlas uint64, lookup compiler.SpriteLookup) {
	for _, order := range p.orders {
		start := sort.Search(len(p.primitives), func(i int) bool { return p.primitives[i].Order >= order })
		for i := start; i < len(p.primitives) && p.primitives[i].Order == order; i++ {
			b.Primitive(p.options.Tile, p.primitives[i], lookup)
		}
		first := sort.Search(len(p.symbols), func(i int) bool { return p.symbols[i].Order >= order })
		end := sort.Search(len(p.symbols), func(i int) bool { return p.symbols[i].Order > order })
		b.SymbolLayer(first, end-first, func(offset int) compiler.RenderSymbol { return p.renderSymbol(first+offset, layouts) }, atlas, lookup)
	}
}

// renderSymbol packs every candidate: placement accepts them later.
func (p *Prepared) renderSymbol(i int, layouts map[int]*glyph.PreparedLayout) compiler.RenderSymbol {
	return compiler.RenderSymbol{Symbol: p.symbols[i], Accepted: placement.Accepted{Text: true, Icon: true}, Layout: layouts[i]}
}

func (p *Prepared) metrics(layouts map[int]*glyph.PreparedLayout, assets Assets) []Symbol {
	symbols := make([]Symbol, len(p.symbols))
	for i, candidate := range p.symbols {
		s := Symbol{Candidate: candidate}
		if layout := layouts[i]; layout != nil {
			s.TextReady, s.HasTextBounds = true, true
			s.TextBounds = placement.Box{Left: layout.Bounds.Left, Top: layout.Bounds.Top, Right: layout.Bounds.Right, Bottom: layout.Bounds.Bottom}
		}
		if !glyph.TextEligible(candidate.Text) && assets.FallbackEligible != nil {
			s.TextReady = assets.FallbackEligible(candidate.Text)
		}
		s.TextReady = s.TextReady && candidate.Text != "" && candidate.TextColor.Alpha > 0
		if candidate.IconName != "" && assets.SpriteEntry != nil {
			if entry, ok := assets.SpriteEntry(candidate.IconName); ok && entry.PixelRatio > 0 {
				s.HasSprite = true
				s.Sprite = placement.SpriteMetrics{Width: entry.Width, Height: entry.Height, PixelRatio: entry.PixelRatio}
			}
		}
		symbols[i] = s
	}
	return symbols
}
