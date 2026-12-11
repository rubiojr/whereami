package compiler

import (
	"errors"
	"math"
	"sort"

	"github.com/rubiojr/whereami/pkg/vecmap/geometry"
	"github.com/rubiojr/whereami/pkg/vecmap/glyph"
	"github.com/rubiojr/whereami/pkg/vecmap/placement"
	"github.com/rubiojr/whereami/pkg/vecmap/scene"
	"github.com/rubiojr/whereami/pkg/vecmap/style"
)

// MaxSceneElements retains the fixture's combined geometry, halo/fill and icon
// ceiling. It counts draw elements and also bounds unique vertex scratch sizes.
const MaxSceneElements = MaxTriangles*3 + glyph.MaxPreparedLayouts*glyph.MaxTextRunes*12 + placement.MaxSymbols*6
const MaxSceneTextures = 16_384

var (
	ErrPackingInput  = errors.New("invalid scene packing input")
	ErrPackingClosed = errors.New("scene builder is finalized")
)

// SceneBuilder packs one retained mesh, first-seen logical textures and ordered
// draws. Use NewSceneBuilder; the zero value is invalid. Methods latch the first
// error and then perform no further preparation. Finish returns no partial scene.
// Texture pixel slices are borrowed immutably; geometry inputs are copied. The
// builder is single-owner and must not be copied or used concurrently.
type SceneBuilder struct {
	mesh sections
	// dynamic receives zoom-dependent geometry when split; see Split.
	dynamic sections
	// symbols receives icon and text quads with resident symbols; see
	// ResidentSymbols.
	symbols       sections
	split         bool
	resident      bool
	compact       bool
	packed        bool
	packedSymbols bool
	short         bool
	class         meshClass
	result        scene.Scene
	textures      map[string]uint64
	indexed       bool
	limit         int
	err           error
	closed        bool
	breakDraw     bool
	drawLimit     int
	// borrowed is a StableMesh from an earlier build, published as is, and
	// stablePlan the plan its draws come from; see FragmentBuilder.Borrow.
	borrowed   *scene.Mesh
	stablePlan *StablePlan
	// hidden are the draws of Hidden primitives, which the scene doesn't
	// draw. publish moves them as it does the scene's.
	hidden []scene.Draw
	// labelVertices holds one label's transformed vertices until they are
	// packed, and packedLabel them quantized with PackedSymbols.
	labelVertices []scene.Vertex
	packedLabel   []scene.PackedSymbolVertex
	// halos are where symbolLayer packed each candidate's halo, by index.
	halos []textRange
	// key holds the texture key of the last icon; see iconKey.
	key []byte
	// With ResidentSymbols in a FragmentBuilder, planning records the
	// symbols packed in SymbolMesh, in packing order, and slots where each
	// of a layer's symbols is in it, by index; symbolFirst is where Finish
	// placed SymbolMesh's sections in its indices. See SymbolPlan.
	planning    []plannedSymbol
	slots       []int32
	symbolFirst [scene.LayoutCount]uint32
	// borrowedSymbols is a SymbolMesh from an earlier build, published as
	// is, symbolPlan the plan its draws come from and borrowedAt, by
	// candidate, where each symbol is in it; see BorrowSymbols.
	borrowedSymbols *scene.Mesh
	symbolPlan      *SymbolPlan
	borrowedAt      []int32
}

// NewSceneBuilder selects the output topology. Zero maximumElements selects the
// existing fixture ceiling; positive limits may only lower it.
func NewSceneBuilder(indexed bool, maximumElements int) *SceneBuilder {
	if maximumElements == 0 {
		maximumElements = MaxSceneElements
	}
	b := &SceneBuilder{indexed: indexed, limit: maximumElements, textures: make(map[string]uint64)}
	if maximumElements < 0 || maximumElements > MaxSceneElements {
		b.err = geometry.ErrGeometryLimit
	}
	b.mesh = newSections(indexed, maximumElements)
	b.dynamic = newSections(indexed, maximumElements)
	b.symbols = newSections(indexed, maximumElements)
	return b
}

// sections builds the vertex sections of one mesh, one per scene.Layout. Only
// full is used unless the builder packs compact or packed vertices.
type sections struct {
	full            geometry.Builder[scene.Vertex]
	offsets         geometry.Builder[scene.OffsetVertex]
	positions       geometry.Builder[scene.PositionVertex]
	packedPositions geometry.Builder[scene.PackedPositionVertex]
	packedOffsets   geometry.Builder[scene.PackedOffsetVertex]
	packedDashed    geometry.Builder[scene.PackedDashedVertex]
	packedSymbols   geometry.Builder[scene.PackedSymbolVertex]
	// short reports that the sections store uint16 indices in segments.
	short bool
}

func newSections(indexed bool, maximumElements int) sections {
	return sections{full: geometry.NewBuilder[scene.Vertex](indexed, maximumElements),
		offsets:         geometry.NewBuilder[scene.OffsetVertex](indexed, maximumElements),
		positions:       geometry.NewBuilder[scene.PositionVertex](indexed, maximumElements),
		packedPositions: geometry.NewBuilder[scene.PackedPositionVertex](indexed, maximumElements),
		packedOffsets:   geometry.NewBuilder[scene.PackedOffsetVertex](indexed, maximumElements),
		packedDashed:    geometry.NewBuilder[scene.PackedDashedVertex](indexed, maximumElements),
		packedSymbols:   geometry.NewBuilder[scene.PackedSymbolVertex](indexed, maximumElements)}
}

// Count is the number of draw elements in every section.
func (s *sections) Count() int {
	n := 0
	for layout := range scene.LayoutCount {
		n += s.count(layout)
	}
	return n
}

func (s *sections) vertices() int {
	return len(s.full.Vertices) + len(s.offsets.Vertices) + len(s.positions.Vertices) +
		len(s.packedPositions.Vertices) + len(s.packedOffsets.Vertices) + len(s.packedDashed.Vertices) + len(s.packedSymbols.Vertices)
}

// topology is the index side of the section of a layout.
func (s *sections) topology(layout scene.Layout) *geometry.Topology {
	switch layout {
	case scene.OffsetLayout:
		return &s.offsets.Topology
	case scene.PositionLayout:
		return &s.positions.Topology
	case scene.PackedPositionLayout:
		return &s.packedPositions.Topology
	case scene.PackedOffsetLayout:
		return &s.packedOffsets.Topology
	case scene.PackedDashedLayout:
		return &s.packedDashed.Topology
	case scene.PackedSymbolLayout:
		return &s.packedSymbols.Topology
	}
	return &s.full.Topology
}

// shortIndices makes every section store uint16 indices in segments.
func (s *sections) shortIndices() {
	s.short = true
	s.full.ShortIndices()
	s.offsets.ShortIndices()
	s.positions.ShortIndices()
	s.packedPositions.ShortIndices()
	s.packedOffsets.ShortIndices()
	s.packedDashed.ShortIndices()
	s.packedSymbols.ShortIndices()
}

// count is the number of draw elements in the section of a layout.
func (s *sections) count(layout scene.Layout) int {
	switch layout {
	case scene.OffsetLayout:
		return s.offsets.Count()
	case scene.PositionLayout:
		return s.positions.Count()
	case scene.PackedPositionLayout:
		return s.packedPositions.Count()
	case scene.PackedOffsetLayout:
		return s.packedOffsets.Count()
	case scene.PackedDashedLayout:
		return s.packedDashed.Count()
	case scene.PackedSymbolLayout:
		return s.packedSymbols.Count()
	}
	return s.full.Count()
}

// reserve makes room in the section of a layout.
func (s *sections) reserve(layout scene.Layout, vertices, indices int) {
	switch layout {
	case scene.OffsetLayout:
		s.offsets.Reserve(vertices, indices)
	case scene.PositionLayout:
		s.positions.Reserve(vertices, indices)
	case scene.PackedPositionLayout:
		s.packedPositions.Reserve(vertices, indices)
	case scene.PackedOffsetLayout:
		s.packedOffsets.Reserve(vertices, indices)
	case scene.PackedDashedLayout:
		s.packedDashed.Reserve(vertices, indices)
	case scene.PackedSymbolLayout:
		s.packedSymbols.Reserve(vertices, indices)
	default:
		s.full.Reserve(vertices, indices)
	}
}

// mesh publishes the sections with buffers of their exact length, and the
// position of each section's indices in the shared index buffer.
func (s *sections) mesh(id uint64) (scene.Mesh, [scene.LayoutCount]uint32) {
	s.full.Compact()
	s.offsets.Compact()
	s.positions.Compact()
	s.packedPositions.Compact()
	s.packedOffsets.Compact()
	s.packedDashed.Compact()
	s.packedSymbols.Compact()
	mesh := scene.Mesh{ID: id, Revision: 1, Vertices: s.full.Vertices, Offsets: s.offsets.Vertices, Positions: s.positions.Vertices,
		PackedPositions: s.packedPositions.Vertices, PackedOffsets: s.packedOffsets.Vertices, PackedDashed: s.packedDashed.Vertices,
		PackedSymbols: s.packedSymbols.Vertices, Indices: s.full.Indices, ShortIndices: s.full.Short}
	var first [scene.LayoutCount]uint32
	total := 0
	for layout := range scene.LayoutCount {
		first[layout] = uint32(total)
		topology := s.topology(layout)
		total += len(topology.Indices) + len(topology.Short)
	}
	if s.short && total > len(s.full.Short) {
		mesh.ShortIndices = make([]uint16, 0, total)
		for layout := range scene.LayoutCount {
			mesh.ShortIndices = append(mesh.ShortIndices, s.topology(layout).Short...)
		}
	} else if !s.short && total > len(s.full.Indices) {
		mesh.Indices = make([]uint32, 0, total)
		for layout := range scene.LayoutCount {
			mesh.Indices = append(mesh.Indices, s.topology(layout).Indices...)
		}
	}
	// The scene a builder returns keeps the builder alive. Let go of the
	// sections' own index buffers, which the shared one has replaced.
	*s = sections{}
	return mesh, first
}

// StableMesh, DynamicMesh and SymbolMesh are the fixed scene-local mesh IDs of a
// builder using Split or ResidentSymbols. They never change meaning between
// builds of one fragment, so a retained store can compare each mesh with its
// predecessor.
const (
	StableMesh  = 1
	DynamicMesh = 2
	SymbolMesh  = 3
)

// meshClass is the kind of geometry being packed, which selects its mesh.
type meshClass uint8

const (
	stableClass meshClass = iota
	dynamicClass
	symbolClass
)

// Split routes geometry whose vertices depend on the evaluated style zoom
// (Dynamic primitives and, without ResidentSymbols, all symbol passes) to
// DynamicMesh, keeping fills, patterns and extruded lines in StableMesh. Draw
// order is unchanged: draws name their mesh. The element limit still bounds all
// meshes together. Call before packing; an unsplit builder packs everything into
// mesh one as before.
func (b *SceneBuilder) Split() {
	if b.unused() {
		b.split = true
	}
}

// ResidentSymbols routes every symbol pass to SymbolMesh and packs icon quads at
// icon size one, with the evaluated size in Material.OffsetScale. Text follows
// its layout: a glyph.LayoutMesh marked Unit is packed at EmSize pixels per em
// with the layout's Scale in OffsetScale. Anchors, rotation, atlas coordinates,
// draw order and provenance are unchanged, so a style-zoom change that leaves
// symbol layout alone changes draws only. A size that float32 cannot carry as a
// positive finite factor keeps its baked quad. Call before packing.
func (b *SceneBuilder) ResidentSymbols() {
	if b.unused() {
		b.resident = true
	}
}

// CompactVertices packs vertices without the attributes they do not use: fills
// and patterns as scene.PositionVertex and extruded lines as scene.OffsetVertex,
// in sections of the same meshes. Dashed lines, icons and text keep every
// attribute. Draws name their section in scene.Draw.Layout. Positions, draw
// order and materials are unchanged, so the rendered output is too. The backend
// must implement the sections. Call before packing.
func (b *SceneBuilder) CompactVertices() {
	if b.unused() {
		b.compact = true
	}
}

// PackedVertices packs fills, patterns, extruded and dashed lines in the
// int16 sections of scene.PackedPositionLayout, PackedOffsetLayout and
// PackedDashedLayout, half the bytes of float32. MVT positions are exact and
// directions within 1/8192; a primitive with a coordinate outside the packed
// range keeps float vertices, compact if CompactVertices is set. Icons and
// text keep every attribute. The backend must implement the packed sections.
// Call before packing.
func (b *SceneBuilder) PackedVertices() {
	if b.unused() {
		b.packed = true
	}
}

// PackedSymbols packs icon and text quads in scene.PackedSymbolLayout, half the
// bytes of every attribute: anchors in 1/64 tile unit, pixel offsets in 1/32
// pixel and texture coordinates in 1/65535. A label or icon whose anchor or
// offset lies outside the packed range keeps every attribute. The backend must
// implement the packed layouts. Call before packing.
func (b *SceneBuilder) PackedSymbols() {
	if b.unused() {
		b.packedSymbols = true
	}
}

// ShortIndices packs indices as uint16, half the bytes of uint32. A section
// longer than 65,536 vertices is drawn in segments: each draw names the vertex
// its indices count from in scene.Draw.Base, and geometry that spans segments
// is drawn in several draws. Geometry larger than a segment has the vertices
// its triangles share across a split copied. Triangles, their order and
// materials are unchanged, so the rendered output is too. Needs an indexed
// builder. The backend must implement scene.Mesh.ShortIndices and Draw.Base.
// Call before packing.
func (b *SceneBuilder) ShortIndices() {
	if !b.unused() {
		return
	}
	if !b.indexed {
		b.err = ErrPackingInput
		return
	}
	b.short = true
	b.mesh.shortIndices()
	b.dynamic.shortIndices()
	b.symbols.shortIndices()
}

func (b *SceneBuilder) unused() bool {
	if !b.ready() {
		return false
	}
	if b.elements() != 0 {
		b.err = ErrPackingInput
		return false
	}
	return true
}

func (b *SceneBuilder) elements() int {
	elements, _ := b.borrowedCounts()
	return b.mesh.Count() + b.dynamic.Count() + b.symbols.Count() + elements
}

// borrowedCounts are the draw elements and vertices of a borrowed StableMesh
// and SymbolMesh.
func (b *SceneBuilder) borrowedCounts() (elements, vertices int) {
	for _, mesh := range [...]*scene.Mesh{b.borrowed, b.borrowedSymbols} {
		if mesh == nil {
			continue
		}
		packed := 0
		for layout := range scene.LayoutCount {
			packed += mesh.Len(layout)
		}
		vertices += packed
		if b.indexed {
			elements += mesh.IndexCount()
		} else {
			elements += packed
		}
	}
	return elements, vertices
}

// target selects the mesh receiving the next geometry and its scene-local ID.
func (b *SceneBuilder) target() (*sections, uint64) {
	switch {
	case b.resident && b.class == symbolClass:
		return &b.symbols, SymbolMesh
	case b.split && b.class != stableClass:
		return &b.dynamic, DynamicMesh
	}
	return &b.mesh, StableMesh
}

// Reserve makes room for geometry that Geometry, Extruded or Dashed will pack,
// so packing it does not reallocate. dynamic selects the mesh that receives
// Dynamic geometry when split, and layout the section as Layout reports it. It
// is a hint and never an error: a builder that is not ready ignores it, and
// Finish publishes buffers of their exact length either way. Call after Split
// and CompactVertices.
func (b *SceneBuilder) Reserve(dynamic bool, layout scene.Layout, vertices, indices int) {
	if b.err != nil || b.closed || vertices < 0 || indices < 0 {
		return
	}
	target := &b.mesh
	if dynamic && b.split {
		target = &b.dynamic
	}
	target.reserve(layout, vertices, indices)
}

// Layout is the vertex section that geometry with these attributes is packed
// into: a packed section with PackedVertices, and otherwise every attribute
// unless the builder packs compact vertices.
func (b *SceneBuilder) Layout(directions, distances bool) scene.Layout {
	switch {
	case b.packed && distances:
		return scene.PackedDashedLayout
	case b.packed && directions:
		return scene.PackedOffsetLayout
	case b.packed:
		return scene.PackedPositionLayout
	}
	return b.floatLayout(directions, distances)
}

// floatLayout is the section of geometry without PackedVertices.
func (b *SceneBuilder) floatLayout(directions, distances bool) scene.Layout {
	switch {
	case !b.compact || distances:
		return scene.FullLayout
	case directions:
		return scene.OffsetLayout
	}
	return scene.PositionLayout
}

// publish adds a mesh of exact buffers: growth slack would stay allocated, and
// charged, for as long as the scene is retained. It moves the draws of an
// indexed mesh from their section's indices to the shared index buffer.
// publish adds a mesh to the scene and has its draws count from the start of
// its indices. It returns where its sections start in them.
func (b *SceneBuilder) publish(s *sections, id uint64) [scene.LayoutCount]uint32 {
	mesh, first := s.mesh(id)
	b.result.Meshes = append(b.result.Meshes, mesh)
	if !b.indexed {
		return first
	}
	for _, draws := range [][]scene.Draw{b.result.Draws, b.hidden} {
		for i := range draws {
			if draw := &draws[i]; draw.Mesh == id {
				draw.First += first[draw.Layout]
			}
		}
	}
	return first
}

// offsetScale reports whether size can travel as Material.OffsetScale, where
// zero means one.
func offsetScale(size float64) (float32, bool) {
	scale := float32(size)
	return scale, scale > 0 && !math.IsInf(float64(scale), 0)
}

func (b *SceneBuilder) ready() bool {
	if b.err != nil {
		return false
	}
	if b.closed {
		b.err = ErrPackingClosed
		return false
	}
	if b.textures == nil {
		b.err = ErrPackingInput
		return false
	}
	return true
}

// keyedTexture is Texture with a key that is copied only for a new texture.
func (b *SceneBuilder) keyedTexture(key []byte, width, height int, pixels []byte) uint64 {
	if !b.ready() {
		return 0
	}
	if id, exists := b.textures[string(key)]; exists {
		return id
	}
	return b.Texture(string(key), width, height, pixels)
}

// Texture assigns IDs from one in first-use order. Repeated keys reuse the first
// image, without rechecking later metadata. Pixels remain caller-owned immutable
// storage through the returned scene's lifetime; no upload/copy happens here.
func (b *SceneBuilder) Texture(key string, width, height int, pixels []byte) uint64 {
	if !b.ready() {
		return 0
	}
	if id, exists := b.textures[key]; exists {
		return id
	}
	if width <= 0 || height <= 0 || width > 16384 || height > 16384 || int64(len(pixels)) != int64(width)*int64(height)*4 {
		b.err = ErrPackingInput
		return 0
	}
	if len(b.textures) >= MaxSceneTextures {
		b.err = geometry.ErrGeometryLimit
		return 0
	}
	id := uint64(len(b.textures) + 1)
	b.textures[key] = id
	b.result.Textures = append(b.result.Textures, scene.Texture{ID: id, Revision: 1, Width: width, Height: height, RGBA: pixels})
	return id
}

// GlyphAtlas converts the existing single-channel SDF to owned RGB distance bytes
// with opaque alpha. It uses the reserved logical key "glyph-atlas". Nil skips it.
func (b *SceneBuilder) GlyphAtlas(atlas *glyph.Atlas) uint64 {
	if !b.ready() || atlas == nil {
		return 0
	}
	if id, exists := b.textures["glyph-atlas"]; exists {
		return id
	}
	if atlas.Width <= 0 || atlas.Height <= 0 || atlas.Width > glyph.MaxAtlasSize || atlas.Height > glyph.MaxAtlasSize || len(atlas.Pixels) != atlas.Width*atlas.Height {
		b.err = ErrPackingInput
		return 0
	}
	pixels := make([]byte, len(atlas.Pixels)*4)
	for i, value := range atlas.Pixels {
		pixels[i*4], pixels[i*4+1], pixels[i*4+2], pixels[i*4+3] = value, value, value, 255
	}
	return b.Texture("glyph-atlas", atlas.Width, atlas.Height, pixels)
}

// PackedColor preserves the fixture's integer-to-float32 conversion order.
func PackedColor(c style.Color) [4]float32 {
	return [4]float32{float32(c.Red) / 255, float32(c.Green) / 255, float32(c.Blue) / 255, float32(c.Alpha) / 255}
}

func (b *SceneBuilder) check(vertices int, indices []uint32) bool {
	if !b.ready() {
		return false
	}
	count := vertices
	if indices != nil {
		count = len(indices)
	}
	_, borrowedVertices := b.borrowedCounts()
	used, usedVertices := b.elements(), b.mesh.vertices()+b.dynamic.vertices()+b.symbols.vertices()+borrowedVertices
	if vertices > b.limit || count > b.limit-used || (b.indexed && vertices > b.limit-usedVertices) {
		b.err = geometry.ErrGeometryLimit
		return false
	}
	if count%3 != 0 {
		b.err = ErrPackingInput
		return false
	}
	for _, index := range indices {
		if uint64(index) >= uint64(vertices) {
			b.err = ErrPackingInput
			return false
		}
	}
	return true
}

// Geometry packs tile-local XY geometry and appends/coalesces its ordered draw.
// Expanded output writes directly into its final buffer, avoiding a conversion
// slice. Indexed output preserves source topology through geometry.Builder.
func (b *SceneBuilder) Geometry(mesh geometry.Mesh, material scene.Material, clip [4]float32) {
	if !b.check(len(mesh.Vertices), mesh.Indices) {
		return
	}
	b.geometry(mesh, nil, nil, material, clip)
}

// Extruded packs width-independent line geometry: anchors as tile-local XY and
// unit directions as offsets. The material's OffsetScale supplies the half width
// in logical pixels and its offsets follow the map. directions parallels
// mesh.Vertices. The same vertices serve every evaluated width.
func (b *SceneBuilder) Extruded(mesh geometry.Mesh, directions []geometry.Point, halfWidth float64, material scene.Material, clip [4]float32) {
	if !b.ready() {
		return
	}
	b.extruded(mesh, directions, nil, halfWidth, material, clip)
}

func (b *SceneBuilder) extruded(mesh geometry.Mesh, directions []geometry.Point, distances []float64, halfWidth float64, material scene.Material, clip [4]float32) {
	if len(directions) != len(mesh.Vertices) || !(halfWidth > 0) || math.IsInf(halfWidth, 0) {
		b.err = ErrPackingInput
		return
	}
	if !b.check(len(mesh.Vertices), mesh.Indices) {
		return
	}
	material.MapAligned, material.OffsetScale = true, float32(halfWidth)
	b.geometry(mesh, directions, distances, material, clip)
}

// Dashed packs Extruded geometry with the distance along each path in vertex U
// and makes the material scene.Dashed: unit is the line width in tile units and
// pattern its dash array in multiples of it. distances parallels mesh.Vertices.
// The same vertices serve every evaluated width and every scale of the pattern.
func (b *SceneBuilder) Dashed(mesh geometry.Mesh, directions []geometry.Point, distances []float64, halfWidth, unit float64, pattern geometry.DashPattern, material scene.Material, clip [4]float32) {
	if !b.ready() {
		return
	}
	if len(distances) != len(mesh.Vertices) || !(unit > 0) || math.IsInf(unit, 0) || !(pattern[0] > 0) {
		b.err = ErrPackingInput
		return
	}
	material.Kind, material.DashUnit = scene.Dashed, float32(unit)
	for i, dash := range pattern {
		material.Dashes[i] = float32(dash)
	}
	// Extruded checks the remaining input before anything is packed.
	b.extruded(mesh, directions, distances, halfWidth, material, clip)
}

func (b *SceneBuilder) geometry(mesh geometry.Mesh, directions []geometry.Point, distances []float64, material scene.Material, clip [4]float32) {
	vertex := func(index int) scene.Vertex {
		point := mesh.Vertices[index]
		packed := scene.Vertex{X: float32(point.X), Y: float32(point.Y)}
		if directions != nil {
			packed.OffsetX, packed.OffsetY = float32(directions[index].X), float32(directions[index].Y)
		}
		if distances != nil {
			packed.U = float32(distances[index])
		}
		return packed
	}
	target, id := b.target()
	if id == StableMesh && b.borrowed != nil {
		b.err = ErrPackingInput // the borrowed StableMesh is complete
		return
	}
	layout := b.Layout(directions != nil, distances != nil)
	if layout.Packed() {
		first := target.count(layout)
		if b.packGeometry(target, layout, mesh, directions, distances) {
			b.draw(target, id, layout, first, material, clip)
			return
		}
		// A coordinate outside the packed range keeps float vertices.
		layout = b.floatLayout(directions != nil, distances != nil)
	}
	first := target.count(layout)
	switch layout {
	case scene.OffsetLayout:
		b.err = appendGeometry(&target.offsets, b.indexed, mesh, func(index int) scene.OffsetVertex {
			v := vertex(index)
			return scene.OffsetVertex{X: v.X, Y: v.Y, OffsetX: v.OffsetX, OffsetY: v.OffsetY}
		})
	case scene.PositionLayout:
		b.err = appendGeometry(&target.positions, b.indexed, mesh, func(index int) scene.PositionVertex {
			v := vertex(index)
			return scene.PositionVertex{X: v.X, Y: v.Y}
		})
	default:
		b.err = appendGeometry(&target.full, b.indexed, mesh, vertex)
	}
	b.draw(target, id, layout, first, material, clip)
}

// packGeometry packs a checked mesh into a packed section, reporting false,
// with nothing packed, if a position or direction lies outside its range.
func (b *SceneBuilder) packGeometry(target *sections, layout scene.Layout, mesh geometry.Mesh, directions []geometry.Point, distances []float64) bool {
	switch layout {
	case scene.PackedPositionLayout:
		vertices, ok := packVertices(mesh, nil, nil, func(x, y, _, _ int16, _ float32) scene.PackedPositionVertex {
			return scene.PackedPositionVertex{X: x, Y: y}
		})
		if ok {
			b.err = appendPacked(&target.packedPositions, b.indexed, mesh, vertices)
		}
		return ok
	case scene.PackedOffsetLayout:
		vertices, ok := packVertices(mesh, directions, nil, func(x, y, dx, dy int16, _ float32) scene.PackedOffsetVertex {
			return scene.PackedOffsetVertex{X: x, Y: y, OffsetX: dx, OffsetY: dy}
		})
		if ok {
			b.err = appendPacked(&target.packedOffsets, b.indexed, mesh, vertices)
		}
		return ok
	}
	vertices, ok := packVertices(mesh, directions, distances, func(x, y, dx, dy int16, u float32) scene.PackedDashedVertex {
		return scene.PackedDashedVertex{X: x, Y: y, OffsetX: dx, OffsetY: dy, U: u}
	})
	if ok {
		b.err = appendPacked(&target.packedDashed, b.indexed, mesh, vertices)
	}
	return ok
}

// packVertices quantizes a mesh's vertices, with directions and distances when
// set, reporting false if any lies outside the packed range.
func packVertices[T any](mesh geometry.Mesh, directions []geometry.Point, distances []float64, vertex func(x, y, dx, dy int16, u float32) T) ([]T, bool) {
	packed := make([]T, len(mesh.Vertices))
	for i, point := range mesh.Vertices {
		x, y, ok := scene.PackPosition(point.X, point.Y)
		var dx, dy int16
		if ok && directions != nil {
			dx, dy, ok = scene.PackOffset(directions[i].X, directions[i].Y)
		}
		if !ok {
			return nil, false
		}
		var u float32
		if distances != nil {
			u = float32(distances[i])
		}
		packed[i] = vertex(x, y, dx, dy, u)
	}
	return packed, true
}

// appendPacked packs quantized vertices with the mesh's topology, as
// appendGeometry does.
func appendPacked[T any](target *geometry.Builder[T], indexed bool, mesh geometry.Mesh, vertices []T) error {
	if indexed {
		return target.Append(vertices, mesh.Indices)
	}
	if mesh.Indices != nil {
		for _, index := range mesh.Indices {
			target.Vertices = append(target.Vertices, vertices[index])
		}
		return nil
	}
	target.Vertices = append(target.Vertices, vertices...)
	return nil
}

// appendGeometry packs a checked mesh. Expanded output writes directly into its
// final buffer; indexed output preserves source topology through the builder.
func appendGeometry[T any](target *geometry.Builder[T], indexed bool, mesh geometry.Mesh, vertex func(int) T) error {
	if indexed {
		vertices := make([]T, len(mesh.Vertices))
		for i := range mesh.Vertices {
			vertices[i] = vertex(i)
		}
		return target.Append(vertices, mesh.Indices)
	}
	if mesh.Indices != nil {
		for _, index := range mesh.Indices {
			target.Vertices = append(target.Vertices, vertex(int(index)))
		}
		return nil
	}
	for i := range mesh.Vertices {
		target.Vertices = append(target.Vertices, vertex(i))
	}
	return nil
}

// ExpandedText consumes packed XYUV triangles for an expanded builder only.
// Transform arithmetic preserves the original Sincos/TransformTextVertex order.
func (b *SceneBuilder) ExpandedText(anchor geometry.Point, vertices []float32, offset geometry.Point, angle float64, material scene.Material) {
	b.expandedText(anchor, vertices, offset, angle, material)
}

func (b *SceneBuilder) expandedText(anchor geometry.Point, vertices []float32, offset geometry.Point, angle float64, material scene.Material) (scene.Layout, int) {
	if !b.ready() {
		return scene.FullLayout, 0
	}
	if b.indexed || len(vertices)%4 != 0 {
		b.err = ErrPackingInput
		return scene.FullLayout, 0
	}
	if !b.check(len(vertices)/4, nil) {
		return scene.FullLayout, 0
	}
	sin, cos := math.Sincos(angle)
	transformed := b.labelVertices[:0]
	for i := 0; i < len(vertices); i += 4 {
		vertex := geometry.TextVertex{X: vertices[i], Y: vertices[i+1], U: vertices[i+2], V: vertices[i+3]}
		transformed = append(transformed, geometry.TransformTextVertex(anchor, vertex, offset, sin, cos))
	}
	b.labelVertices = transformed
	return b.label(nil, material)
}

// IndexedText accepts known topology in either output mode (including icon quads
// in expanded scenes), reusing the original transformed scratch buffer and builder.
func (b *SceneBuilder) IndexedText(anchor geometry.Point, vertices []geometry.TextVertex, indices []uint32, offset geometry.Point, angle float64, material scene.Material) {
	b.indexedText(anchor, vertices, indices, offset, angle, material)
}

func (b *SceneBuilder) indexedText(anchor geometry.Point, vertices []geometry.TextVertex, indices []uint32, offset geometry.Point, angle float64, material scene.Material) (scene.Layout, int) {
	if !b.check(len(vertices), indices) {
		return scene.FullLayout, 0
	}
	sin, cos := math.Sincos(angle)
	transformed := b.labelVertices[:0]
	for _, vertex := range vertices {
		transformed = append(transformed, geometry.TransformTextVertex(anchor, vertex, offset, sin, cos))
	}
	b.labelVertices = transformed
	return b.label(indices, material)
}

// label packs and draws one label's or icon's checked vertices, labelVertices,
// in PackedSymbolLayout when PackedSymbols is set and they fit, and otherwise
// with every attribute. It returns the section and where the draw starts in it.
func (b *SceneBuilder) label(indices []uint32, material scene.Material) (scene.Layout, int) {
	target, id := b.target()
	if id == SymbolMesh && b.borrowedSymbols != nil {
		b.err = ErrPackingInput // the borrowed SymbolMesh is complete
		return scene.FullLayout, 0
	}
	if b.packedSymbols {
		packed, fits := b.packedLabel[:0], true
		for _, vertex := range b.labelVertices {
			var p scene.PackedSymbolVertex
			if p, fits = scene.PackSymbol(vertex); !fits {
				break
			}
			packed = append(packed, p)
		}
		b.packedLabel = packed
		if fits {
			first := target.count(scene.PackedSymbolLayout)
			b.err = target.packedSymbols.Append(packed, indices)
			b.draw(target, id, scene.PackedSymbolLayout, first, material, [4]float32{})
			return scene.PackedSymbolLayout, first
		}
	}
	first := target.count(scene.FullLayout)
	b.err = target.full.Append(b.labelVertices, indices)
	b.draw(target, id, scene.FullLayout, first, material, [4]float32{})
	return scene.FullLayout, first
}

// draw records a range of one section, one draw per segment it spans with
// ShortIndices. Its First counts from the start of that section until Finish
// places the sections' indices in one buffer.
func (b *SceneBuilder) draw(target *sections, id uint64, layout scene.Layout, first int, material scene.Material, clip [4]float32) {
	end := target.count(layout)
	if b.err != nil || end == first {
		return
	}
	draw := scene.Draw{Mesh: id, First: uint32(first), Count: uint32(end - first), Material: material, Clip: clip, Layout: layout}
	if !b.short {
		b.appendDraw(draw)
		return
	}
	segments := target.topology(layout).Segments
	// The range starts in the last segment that starts at or before it.
	next := sort.Search(len(segments), func(i int) bool { return segments[i].First > first })
	for i := next - 1; i < len(segments) && segments[i].First < end && b.err == nil; i++ {
		from, to := max(first, segments[i].First), end
		if i+1 < len(segments) {
			to = min(to, segments[i+1].First)
		}
		draw.First, draw.Count, draw.Base = uint32(from), uint32(to-from), uint32(segments[i].Base)
		b.appendDraw(draw)
	}
}

func (b *SceneBuilder) appendDraw(draw scene.Draw) {
	if b.breakDraw {
		if b.drawLimit > 0 && len(b.result.Draws) >= b.drawLimit { // a SceneBuilder has none
			b.err = geometry.ErrGeometryLimit
			return
		}
		b.result.Draws = append(b.result.Draws, draw)
		b.breakDraw = false
	} else {
		b.result.Draws = scene.AppendDraw(b.result.Draws, draw)
	}
}

// Finish validates and seals the builder, returning owned geometry/draw/texture
// metadata with borrowed immutable image bytes. It can be repeated until a caller
// attempts further mutation; mutating methods after Finish latch ErrPackingClosed
// without changing published data. IDs/revisions are one-scene-local, starting at 1.
func (b *SceneBuilder) Finish() (*scene.Scene, error) {
	return b.finish(false)
}

func (b *SceneBuilder) finish(allowEmpty bool) (*scene.Scene, error) {
	if b.err != nil {
		return nil, b.err
	}
	if b.closed {
		return &b.result, nil
	}
	if !b.ready() {
		return nil, b.err
	}
	b.closed = true
	if allowEmpty && b.elements() == 0 {
		b.result = scene.Scene{} // no empty mesh or unused atlas allocation
	} else if !b.split && !b.resident {
		b.publish(&b.mesh, StableMesh)
	} else {
		// A mesh without geometry is omitted; its ID keeps its meaning.
		for _, mesh := range []struct {
			sections *sections
			id       uint64
		}{{&b.mesh, StableMesh}, {&b.dynamic, DynamicMesh}, {&b.symbols, SymbolMesh}} {
			switch {
			case mesh.id == StableMesh && b.borrowed != nil:
				b.result.Meshes = append(b.result.Meshes, *b.borrowed)
			case mesh.id == SymbolMesh && b.borrowedSymbols != nil:
				b.result.Meshes = append(b.result.Meshes, *b.borrowedSymbols)
			case mesh.sections.Count() > 0:
				first := b.publish(mesh.sections, mesh.id)
				if mesh.id == SymbolMesh {
					b.symbolFirst = first
				}
			}
		}
	}
	// A borrowed mesh passed these checks in the build it comes from.
	if err := b.result.ValidateExcept(func(mesh *scene.Mesh) bool {
		return b.borrowed != nil && mesh.ID == StableMesh || b.borrowedSymbols != nil && mesh.ID == SymbolMesh
	}); err != nil {
		b.err = err
		return nil, err
	}
	return &b.result, nil
}

// borrowDraw draws a borrowed primitive from the range its run had in the
// build the StableMesh comes from, with the material checks of Extruded and
// Dashed.
func (b *SceneBuilder) borrowDraw(primitive Primitive, material scene.Material, clip [4]float32) {
	if b.stablePlan == nil || primitive.StableRun < 1 || primitive.StableRun > len(b.stablePlan.runs) {
		b.err = ErrPackingInput
		return
	}
	run := b.stablePlan.runs[primitive.StableRun-1]
	if !run.drawn {
		b.err = ErrStableMismatch // a pattern sprite now packs geometry
		return
	}
	switch primitive.borrowed {
	case dashedShape:
		if !(primitive.DashUnit > 0) || math.IsInf(primitive.DashUnit, 0) || !(primitive.Dashes[0] > 0) {
			b.err = ErrPackingInput
			return
		}
		material.Kind, material.DashUnit = scene.Dashed, float32(primitive.DashUnit)
		for i, dash := range primitive.Dashes {
			material.Dashes[i] = float32(dash)
		}
		fallthrough
	case extrudedShape:
		if !(primitive.HalfWidth > 0) || math.IsInf(primitive.HalfWidth, 0) {
			b.err = ErrPackingInput
			return
		}
		material.MapAligned, material.OffsetScale = true, float32(primitive.HalfWidth)
	}
	if primitive.Hidden {
		return
	}
	for _, draw := range b.stablePlan.draws[run.from:run.to] {
		b.appendDraw(scene.Draw{Mesh: StableMesh, First: draw.first, Count: draw.count, Material: material, Clip: clip, Layout: run.layout, Base: draw.base})
	}
}
