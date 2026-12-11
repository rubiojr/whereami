package compiler

import (
	"fmt"
	"math"
	"slices"
	"testing"

	"github.com/rubiojr/whereami/pkg/vecmap/geometry"
	"github.com/rubiojr/whereami/pkg/vecmap/glyph"
	"github.com/rubiojr/whereami/pkg/vecmap/placement"
	"github.com/rubiojr/whereami/pkg/vecmap/scene"
	"github.com/rubiojr/whereami/pkg/vecmap/sprite"
	"github.com/rubiojr/whereami/pkg/vecmap/style"
	"github.com/rubiojr/whereami/pkg/vecmap/view"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var symbolFormats = []symbolFormat{{}, {indexed: true}, {indexed: true, packed: true}, {indexed: true, short: true}, {indexed: true, packed: true, short: true}}

// symbolSprites is symbolSprite, with an image twice as wide, one without a
// pixel ratio and one that is missing.
func symbolSprites(name string, color style.Color, opacity float64) (sprite.Image, bool) {
	switch name {
	case "missing":
		return sprite.Image{}, false
	case "wide":
		return sprite.Image{Pixels: make([]byte, 12*4*4), Width: 12, Height: 4, PixelRatio: 2}, true
	case "flat":
		return sprite.Image{Pixels: make([]byte, 6*4*4), Width: 6, Height: 4}, true
	}
	return symbolSprite(name, color, opacity)
}

// symbolBuild is a fragment of symbols and the plan of its SymbolMesh.
type symbolBuild struct {
	scene    *scene.Scene
	sources  []DrawSource
	plan     *SymbolPlan
	borrowed bool
}

// buildSymbols packs each layer of symbols in a split, resident builder of
// format, borrowing the SymbolMesh of base if it is given.
func buildSymbols(t *testing.T, format symbolFormat, layers [][]RenderSymbol, base *symbolBuild, maximumElements int) (symbolBuild, error) {
	t.Helper()
	b := NewFragmentBuilder(format.indexed, maximumElements, 0)
	b.Split()
	b.ResidentSymbols()
	if format.packed {
		b.PackedSymbols()
	}
	if format.short {
		b.ShortIndices()
	}
	items := slices.Concat(layers...)
	at := func(i int) RenderSymbol { return items[i] }
	var built symbolBuild
	if base != nil {
		built.borrowed = b.BorrowSymbols(symbolMeshOf(base.scene), base.plan, len(items), at, symbolSprites)
	}
	atlas := b.GlyphAtlas(&glyph.Atlas{Width: 1, Height: 1, Pixels: []byte{90}})
	b.ReserveSymbols(len(items), at)
	first := 0
	for _, layer := range layers {
		b.SymbolLayer(first, len(layer), func(i int) RenderSymbol { return layer[i] }, atlas, symbolSprites)
		first += len(layer)
	}
	result, sources, err := b.Finish()
	if err != nil {
		return built, err
	}
	built.scene, built.sources, built.plan = result, sources, b.SymbolPlan()
	return built, nil
}

func symbolMeshOf(s *scene.Scene) scene.Mesh {
	for _, mesh := range s.Meshes {
		if mesh.ID == SymbolMesh {
			return mesh
		}
	}
	return scene.Mesh{}
}

// planSymbols are labels of two layers: an icon with haloed text, text
// without a halo, an icon alone, text whose sprite is missing, a rejected
// label, and in the second layer a label spaced along a line, two points
// and text without quads.
func planSymbols(indexed bool) [][]RenderSymbol {
	full := residentSymbol(indexed, true, 12, 1)
	plain := full
	plain.Symbol.Anchor, plain.Symbol.HaloWidth, plain.Symbol.IconName = geometry.Point{X: 40, Y: 30}, 0, ""
	icon := full
	icon.Symbol.Anchor, icon.Symbol.IconLineAngle, icon.Layout = geometry.Point{X: 70, Y: 50}, 0.4, nil
	missing := full
	missing.Symbol.Anchor, missing.Symbol.IconName = geometry.Point{X: 90, Y: 10}, "missing"
	rejected := full
	rejected.Accepted = placement.Accepted{}
	spaced := full
	spaced.Symbol.Order, spaced.Symbol.Spaced, spaced.Symbol.Anchor = 5, true, geometry.Point{X: 20, Y: 60}
	later := full
	later.Symbol.Order, later.Symbol.Anchor = 5, geometry.Point{X: 100, Y: 100}
	// Outside the packed range, a label keeps every attribute.
	far := full
	far.Symbol.Order, far.Symbol.Anchor = 5, geometry.Point{X: 600, Y: 40}
	// Text without glyph quads packs none.
	empty := plain
	empty.Symbol.Order, empty.Layout = 5, &glyph.PreparedLayout{TextLayout: glyph.TextLayout{Scale: 0.5}, LayoutMesh: glyph.LayoutMesh{Unit: true}}
	return [][]RenderSymbol{{full, plain, icon, missing, rejected}, {spaced, later, far, empty}}
}

// rezoomed are layers at another style zoom: sizes, colors and halos change,
// which change draws, and spaced labels move.
func rezoomed(layers [][]RenderSymbol, indexed bool) [][]RenderSymbol {
	out := make([][]RenderSymbol, len(layers))
	for i, layer := range layers {
		out[i] = slices.Clone(layer)
		for j := range out[i] {
			item := &out[i][j]
			item.Symbol.TextSize, item.Symbol.IconSize = 14, 1.5
			if item.Layout != nil && (len(item.Layout.Vertices) > 0 || len(item.Layout.Expanded) > 0) {
				item.Layout = symbolLayout(indexed, true, 14/glyph.EmSize)
			}
			item.Symbol.TextColor, item.Symbol.IconColor, item.Symbol.IconOpacity = style.Color{Green: 200, Alpha: 255}, style.Color{Blue: 9, Alpha: 255}, 0.5
			if item.Symbol.HaloWidth > 0 {
				item.Symbol.HaloWidth, item.Symbol.HaloBlur, item.Symbol.HaloColor = 2, 1, style.Color{Red: 30, Alpha: 128}
			}
			if item.Symbol.Spaced {
				item.Symbol.Anchor.X, item.Symbol.LineAngle = item.Symbol.Anchor.X+5, 1.1
			}
		}
	}
	return out
}

// firstVertex is the address of a mesh's first symbol vertex.
func firstVertex(mesh scene.Mesh) any {
	if len(mesh.PackedSymbols) > 0 {
		return &mesh.PackedSymbols[0]
	}
	if len(mesh.Vertices) > 0 {
		return &mesh.Vertices[0]
	}
	return nil
}

func TestSpacedSymbolsPackWithZoomDependentGeometry(t *testing.T) {
	point := residentSymbol(true, true, 12, 1)
	spaced := point
	spaced.Symbol.Spaced, spaced.Symbol.Anchor, spaced.Symbol.IconName = true, geometry.Point{X: 30, Y: 30}, ""
	_, _, dashed := splitPrimitives(true)
	for _, test := range []struct {
		split, resident bool
		meshes, draws   []uint64 // the dashed line, the point's icon, then the halo and fill of each label
	}{
		{false, false, []uint64{StableMesh}, []uint64{StableMesh, StableMesh, StableMesh, StableMesh, StableMesh, StableMesh}},
		{true, false, []uint64{DynamicMesh}, []uint64{DynamicMesh, DynamicMesh, DynamicMesh, DynamicMesh, DynamicMesh, DynamicMesh}},
		{false, true, []uint64{StableMesh, SymbolMesh}, []uint64{StableMesh, SymbolMesh, SymbolMesh, StableMesh, SymbolMesh, StableMesh}},
		{true, true, []uint64{DynamicMesh, SymbolMesh}, []uint64{DynamicMesh, SymbolMesh, SymbolMesh, DynamicMesh, SymbolMesh, DynamicMesh}},
	} {
		pack := func(items []RenderSymbol) (*scene.Scene, *FragmentBuilder) {
			b := NewFragmentBuilder(true, 0, 0)
			if test.split {
				b.Split()
			}
			if test.resident {
				b.ResidentSymbols()
			}
			at := func(i int) RenderSymbol { return items[i] }
			b.Reserve([]Primitive{dashed})
			b.ReserveSymbols(len(items), at)
			b.Primitive(view.TileID{}, dashed, nil)
			atlas := b.GlyphAtlas(&glyph.Atlas{Width: 1, Height: 1, Pixels: []byte{90}})
			b.SymbolLayer(0, len(items), at, atlas, symbolSprite)
			result, _, err := b.Finish()
			require.NoError(t, err)
			return result, b
		}
		result, _ := pack([]RenderSymbol{point, spaced})
		var meshes, draws []uint64
		for _, mesh := range result.Meshes {
			meshes = append(meshes, mesh.ID)
		}
		for _, draw := range result.Draws {
			draws = append(draws, draw.Mesh)
		}
		assert.Equal(t, test.meshes, meshes, "split %t resident %t", test.split, test.resident)
		assert.Equal(t, test.draws, draws, "split %t resident %t", test.split, test.resident)
		// Room is reserved in each mesh the labels pack in: the point's icon
		// and text, and the spaced label's text.
		b := NewFragmentBuilder(true, 0, 0)
		if test.split {
			b.Split()
		}
		if test.resident {
			b.ResidentSymbols()
		}
		b.ReserveSymbols(2, func(i int) RenderSymbol { return []RenderSymbol{point, spaced}[i] })
		room := []int{cap(b.packing.mesh.full.Vertices), cap(b.packing.dynamic.full.Vertices), cap(b.packing.symbols.full.Vertices)}
		want := map[[2]bool][]int{{false, false}: {12, 0, 0}, {true, false}: {0, 12, 0}, {false, true}: {4, 0, 8}, {true, true}: {0, 4, 8}}
		assert.Equal(t, want[[2]bool{test.split, test.resident}], room, "split %t resident %t", test.split, test.resident)
		if !test.resident {
			// Without resident symbols the flag changes nothing.
			unspaced := spaced
			unspaced.Symbol.Spaced = false
			want, _ := pack([]RenderSymbol{point, unspaced})
			assert.Equal(t, want, result)
		}
	}
}

func TestBorrowedSymbolsDrawWhatPackingWould(t *testing.T) {
	for _, format := range symbolFormats {
		base, err := buildSymbols(t, format, planSymbols(format.indexed), nil, 0)
		require.NoError(t, err)
		require.NotNil(t, base.plan)
		assert.False(t, base.borrowed)
		assert.Len(t, base.plan.symbols, 8, "every symbol but the spaced one, %+v", format)
		if format.packed {
			mesh := symbolMeshOf(base.scene)
			assert.NotEmpty(t, mesh.PackedSymbols)
			assert.NotEmpty(t, mesh.Vertices, "the far label")
		}

		next := rezoomed(planSymbols(format.indexed), format.indexed)
		got, err := buildSymbols(t, format, next, &base, 0)
		require.NoError(t, err)
		require.True(t, got.borrowed, "%+v", format)
		want, err := buildSymbols(t, format, next, nil, 0)
		require.NoError(t, err)
		require.Equal(t, want.scene, got.scene, "%+v", format)
		require.Equal(t, want.sources, got.sources)
		require.Equal(t, want.plan, got.plan, "the plan a later build borrows")
		assert.NotSame(t, base.plan, got.plan, "the plan holds this build's layouts")
		mesh := symbolMeshOf(got.scene)
		require.NotNil(t, firstVertex(mesh))
		assert.Same(t, firstVertex(symbolMeshOf(base.scene)), firstVertex(mesh), "the fragment shares the base's buffers")
		assert.NotSame(t, firstVertex(symbolMeshOf(want.scene)), firstVertex(mesh))

		// A build borrowing from a borrowing build draws from the same mesh.
		back, err := buildSymbols(t, format, planSymbols(format.indexed), &got, 0)
		require.NoError(t, err)
		require.True(t, back.borrowed)
		assert.Same(t, firstVertex(mesh), firstVertex(symbolMeshOf(back.scene)))
		require.Equal(t, base.scene, back.scene)
		require.Equal(t, base.plan, back.plan)
	}
}

func TestBorrowSymbolsComparesEveryQuad(t *testing.T) {
	for _, format := range symbolFormats {
		base, err := buildSymbols(t, format, planSymbols(format.indexed), nil, 0)
		require.NoError(t, err)
		for name, change := range map[string]func(layers [][]RenderSymbol){
			"anchor":          func(l [][]RenderSymbol) { l[0][0].Symbol.Anchor.X += 0.5 },
			"icon offset":     func(l [][]RenderSymbol) { l[0][0].Symbol.IconOffset.Y += 1 },
			"icon anchor":     func(l [][]RenderSymbol) { l[0][2].Symbol.IconAnchor = "center" },
			"icon rotation":   func(l [][]RenderSymbol) { l[0][0].Symbol.IconRotate += 0.1 },
			"icon line angle": func(l [][]RenderSymbol) { l[0][2].Symbol.IconLineAngle += 0.1 },
			"icon alignment":  func(l [][]RenderSymbol) { l[0][2].Symbol.IconViewportAligned = true },
			"icon image":      func(l [][]RenderSymbol) { l[0][2].Symbol.IconName = "wide" },
			"icon missing":    func(l [][]RenderSymbol) { l[0][2].Symbol.IconName = "missing" },
			"icon found":      func(l [][]RenderSymbol) { l[0][3].Symbol.IconName = "dot" },
			"icon rejected":   func(l [][]RenderSymbol) { l[0][0].Accepted.Icon = false },
			"baked icon":      func(l [][]RenderSymbol) { l[0][2].Symbol.IconSize = 1e-46 }, // below float32
			"text offset":     func(l [][]RenderSymbol) { l[0][1].Symbol.TextOffset.X += 0.25 },
			"text rotation":   func(l [][]RenderSymbol) { l[0][1].Symbol.TextRotate += 0.1 },
			"text line angle": func(l [][]RenderSymbol) { l[0][1].Symbol.LineAngle += 0.1 },
			"text alignment":  func(l [][]RenderSymbol) { l[0][1].Symbol.ViewportAligned = true },
			"text rejected":   func(l [][]RenderSymbol) { l[0][3].Accepted.Text = false },
			"no layout":       func(l [][]RenderSymbol) { l[0][3].Layout = nil },
			"baked layout": func(l [][]RenderSymbol) {
				l[0][1].Layout = symbolLayout(format.indexed, true, 1)
				l[0][1].Layout.Unit = false
			},
			"layout vertices": func(l [][]RenderSymbol) {
				layout := symbolLayout(format.indexed, true, 0.5)
				if format.indexed {
					layout.Vertices[2].X++
				} else {
					layout.Expanded[8]++
				}
				l[0][1].Layout = layout
			},
			"layout indices": func(l [][]RenderSymbol) {
				layout := symbolLayout(format.indexed, true, 0.5)
				if format.indexed {
					layout.Indices = []uint32{0, 2, 1, 0, 3, 2}
				} else {
					layout.Expanded = slices.Concat(layout.Expanded[4:8], layout.Expanded[:4], layout.Expanded[8:])
				}
				l[0][1].Layout = layout
			},
			"text appears": func(l [][]RenderSymbol) { l[1][3].Layout = symbolLayout(format.indexed, true, 0.5) },
			"halo gone":    func(l [][]RenderSymbol) { l[0][0].Symbol.HaloWidth = 0 },
			"halo hidden":  func(l [][]RenderSymbol) { l[0][0].Symbol.HaloColor.Alpha = 0 },
			"halo appears": func(l [][]RenderSymbol) { l[0][1].Symbol.HaloWidth = 1 },
			"layer":        func(l [][]RenderSymbol) { l[1][1].Symbol.Order = 6 },
			"order":        func(l [][]RenderSymbol) { l[0][0], l[0][1] = l[0][1], l[0][0] },
			"spaced now":   func(l [][]RenderSymbol) { l[1][1].Symbol.Spaced = true },
			"no longer spaced": func(l [][]RenderSymbol) {
				l[1][0].Symbol.Spaced = false
			},
			"added":        func(l [][]RenderSymbol) { l[1] = append(l[1], l[1][1]) },
			"removed":      func(l [][]RenderSymbol) { l[0] = l[0][:4] },
			"last removed": func(l [][]RenderSymbol) { l[1] = l[1][:3] },
			"far":          func(l [][]RenderSymbol) { l[1][2].Symbol.Anchor.X += 1 },
		} {
			next := planSymbols(format.indexed)
			change(next)
			got, err := buildSymbols(t, format, next, &base, 0)
			require.NoError(t, err, name)
			assert.False(t, got.borrowed, "%s, %+v", name, format)
			want, err := buildSymbols(t, format, next, nil, 0)
			require.NoError(t, err)
			require.Equal(t, want, got, "%s, %+v", name, format)
		}
	}
	// A builder borrows only a SymbolMesh it packs the same way, before
	// packing.
	base, err := buildSymbols(t, symbolFormat{indexed: true}, planSymbols(true), nil, 0)
	require.NoError(t, err)
	items := slices.Concat(planSymbols(true)...)
	at := func(i int) RenderSymbol { return items[i] }
	mesh := symbolMeshOf(base.scene)
	for name, borrow := range map[string]func(b *FragmentBuilder) bool{
		"packed": func(b *FragmentBuilder) bool {
			b.PackedSymbols()
			return b.BorrowSymbols(mesh, base.plan, len(items), at, symbolSprites)
		},
		"short": func(b *FragmentBuilder) bool {
			b.ShortIndices()
			return b.BorrowSymbols(mesh, base.plan, len(items), at, symbolSprites)
		},
		"no plan": func(b *FragmentBuilder) bool { return b.BorrowSymbols(mesh, nil, len(items), at, symbolSprites) },
		"another mesh": func(b *FragmentBuilder) bool {
			m := mesh
			m.ID = StableMesh
			return b.BorrowSymbols(m, base.plan, len(items), at, symbolSprites)
		},
		"no accessor": func(b *FragmentBuilder) bool { return b.BorrowSymbols(mesh, base.plan, len(items), nil, symbolSprites) },
		"too many": func(b *FragmentBuilder) bool {
			return b.BorrowSymbols(mesh, base.plan, placement.MaxSymbols+1, at, symbolSprites)
		},
		"twice": func(b *FragmentBuilder) bool {
			return b.BorrowSymbols(mesh, base.plan, len(items), at, symbolSprites) && b.BorrowSymbols(mesh, base.plan, len(items), at, symbolSprites)
		},
		"after packing": func(b *FragmentBuilder) bool {
			b.SymbolLayer(0, 1, at, 0, symbolSprites)
			return b.BorrowSymbols(mesh, base.plan, len(items), at, symbolSprites)
		},
		"after a draw": func(b *FragmentBuilder) bool {
			b.packing.result.Draws = append(b.packing.result.Draws, scene.Draw{})
			return b.BorrowSymbols(mesh, base.plan, len(items), at, symbolSprites)
		},
	} {
		b := NewFragmentBuilder(true, 0, 0)
		b.Split()
		b.ResidentSymbols()
		assert.False(t, borrow(b), name)
	}
	b := NewFragmentBuilder(true, 0, 0)
	b.Split()
	assert.False(t, b.BorrowSymbols(mesh, base.plan, len(items), at, symbolSprites), "without resident symbols")
	assert.Nil(t, b.SymbolPlan(), "before Finish")
}

// Symbols that packing refuses fail the build whether or not it borrows.
func TestBorrowSymbolsLeavesPackingErrors(t *testing.T) {
	base, err := buildSymbols(t, symbolFormat{indexed: true}, planSymbols(true), nil, 0)
	require.NoError(t, err)
	for name, change := range map[string]func(l [][]RenderSymbol){
		"sprite ratio": func(l [][]RenderSymbol) { l[0][2].Symbol.IconName = "flat" },
		"text scale":   func(l [][]RenderSymbol) { l[0][1].Layout = symbolLayout(true, true, 1e-46) },
	} {
		next := planSymbols(true)
		change(next)
		_, err := buildSymbols(t, symbolFormat{indexed: true}, next, &base, 0)
		assert.ErrorIs(t, err, ErrPackingInput, name)
	}
}

// A symbol that changes mesh between SymbolLayer's traversals fails the
// build rather than its plan.
func TestSymbolPlanNeedsTheSameSymbolsInEveryPass(t *testing.T) {
	item := residentSymbol(true, true, 12, 1)
	passes := 0
	b := NewFragmentBuilder(true, 0, 0)
	b.Split()
	b.ResidentSymbols()
	b.SymbolLayer(0, 1, func(int) RenderSymbol {
		passes++
		changed := item
		changed.Symbol.Spaced = passes == 1
		return changed
	}, 0, symbolSprites)
	_, _, err := b.Finish()
	assert.ErrorIs(t, err, ErrPackingInput)
}

func TestSymbolPlanNeedsASymbolMesh(t *testing.T) {
	spaced := residentSymbol(true, true, 12, 1)
	spaced.Symbol.Spaced = true
	built, err := buildSymbols(t, symbolFormat{indexed: true}, [][]RenderSymbol{{spaced}}, nil, 0)
	require.NoError(t, err)
	assert.Nil(t, built.plan)
	assert.Len(t, built.scene.Meshes, 1)
}

func TestBorrowedSymbolMeshTakesNoOtherQuads(t *testing.T) {
	base, err := buildSymbols(t, symbolFormat{indexed: true}, planSymbols(true), nil, 0)
	require.NoError(t, err)
	items := slices.Concat(planSymbols(true)...)
	at := func(i int) RenderSymbol { return items[i] }
	b := NewFragmentBuilder(true, 0, 0)
	b.Split()
	b.ResidentSymbols()
	require.True(t, b.BorrowSymbols(symbolMeshOf(base.scene), base.plan, len(items), at, symbolSprites))
	// A candidate BorrowSymbols didn't compare.
	b.SymbolLayer(len(items), 1, at, 0, symbolSprites)
	_, _, err = b.Finish()
	assert.ErrorIs(t, err, ErrPackingInput)
	// Nor a symbol it compared as spaced.
	b = NewFragmentBuilder(true, 0, 0)
	b.Split()
	b.ResidentSymbols()
	require.True(t, b.BorrowSymbols(symbolMeshOf(base.scene), base.plan, len(items), at, symbolSprites))
	unspaced := slices.Clone(items)
	unspaced[5].Symbol.Spaced = false
	b.SymbolLayer(0, len(unspaced), func(i int) RenderSymbol { return unspaced[i] }, 0, symbolSprites)
	_, _, err = b.Finish()
	assert.ErrorIs(t, err, ErrPackingInput)
	// Nor quads packed without a plan.
	b = NewFragmentBuilder(true, 0, 0)
	b.Split()
	b.ResidentSymbols()
	require.True(t, b.BorrowSymbols(symbolMeshOf(base.scene), base.plan, len(items), at, symbolSprites))
	b.packing.class = symbolClass
	b.packing.IndexedText(geometry.Point{}, []geometry.TextVertex{{}, {}, {}}, []uint32{0, 1, 2}, geometry.Point{}, 0, scene.Material{Kind: scene.Image})
	_, _, err = b.Finish()
	assert.ErrorIs(t, err, ErrPackingInput)
}

// A borrowing build makes room only for the symbols it packs.
func TestBorrowedSymbolsReserveNoRoom(t *testing.T) {
	for _, format := range symbolFormats {
		base, err := buildSymbols(t, format, planSymbols(format.indexed), nil, 0)
		require.NoError(t, err)
		items := slices.Concat(planSymbols(format.indexed)...)
		at := func(i int) RenderSymbol { return items[i] }
		b := NewFragmentBuilder(format.indexed, 0, 0)
		b.Split()
		b.ResidentSymbols()
		if format.packed {
			b.PackedSymbols()
		}
		if format.short {
			b.ShortIndices()
		}
		require.True(t, b.BorrowSymbols(symbolMeshOf(base.scene), base.plan, len(items), at, symbolSprites))
		b.ReserveSymbols(len(items), at)
		assert.Zero(t, cap(b.packing.symbols.full.Vertices)+cap(b.packing.symbols.packedSymbols.Vertices), "%+v", format)
		assert.Positive(t, cap(b.packing.dynamic.full.Vertices)+cap(b.packing.dynamic.packedSymbols.Vertices), "the spaced label")
	}
}

// Labels past the first 65,536 vertices of a mesh with ShortIndices lie in
// later segments, which borrowed draws name as packed ones do.
func TestBorrowedSymbolsKeepTheirSegments(t *testing.T) {
	big := func(quads int) *glyph.PreparedLayout {
		layout := &glyph.PreparedLayout{TextLayout: glyph.TextLayout{Scale: 0.5}, LayoutMesh: glyph.LayoutMesh{Unit: true}}
		for i := range quads {
			quad := geometry.TextQuad(float64(i%100), 0, float64(i%100)+1, 1, 0, 0, 1, 1)
			first := uint32(len(layout.Vertices))
			layout.Vertices = append(layout.Vertices, quad[:]...)
			layout.Indices = append(layout.Indices, first, first+1, first+2, first, first+2, first+3)
		}
		return layout
	}
	label := residentSymbol(true, true, 12, 1)
	label.Symbol.IconName, label.Layout = "", big(7000)
	layer := []RenderSymbol{label, label, label}
	format := symbolFormat{indexed: true, packed: true, short: true}
	base, err := buildSymbols(t, format, [][]RenderSymbol{layer}, nil, 0)
	require.NoError(t, err)
	require.Positive(t, base.plan.symbols[2].text.base)
	next := slices.Clone(layer)
	for i := range next {
		next[i].Symbol.TextSize, next[i].Layout = 14, big(7000)
	}
	got, err := buildSymbols(t, format, [][]RenderSymbol{next}, &base, 0)
	require.NoError(t, err)
	require.True(t, got.borrowed)
	want, err := buildSymbols(t, format, [][]RenderSymbol{next}, nil, 0)
	require.NoError(t, err)
	require.Equal(t, want.scene.Draws, got.scene.Draws)
}

// A borrowed SymbolMesh counts against the element limit.
func TestBorrowedSymbolsCountAgainstTheLimit(t *testing.T) {
	base, err := buildSymbols(t, symbolFormat{indexed: true}, planSymbols(true), nil, 0)
	require.NoError(t, err)
	borrowed := symbolMeshOf(base.scene)
	spaced := 12 // indices of the spaced label's icon and text
	for _, test := range []struct {
		limit int
		err   error
	}{
		{borrowed.IndexCount() + spaced, nil},
		{borrowed.IndexCount() + spaced - 1, geometry.ErrGeometryLimit},
	} {
		got, err := buildSymbols(t, symbolFormat{indexed: true}, planSymbols(true), &base, test.limit)
		assert.True(t, got.borrowed)
		assert.ErrorIs(t, err, test.err, "limit %d", test.limit)
	}
}

func TestSymbolPlanRetainedBytes(t *testing.T) {
	var plan *SymbolPlan
	assert.Zero(t, plan.RetainedBytes())
	base, err := buildSymbols(t, symbolFormat{indexed: true}, planSymbols(true), nil, 0)
	require.NoError(t, err)
	assert.Greater(t, base.plan.RetainedBytes(), uint64(6*100))
}

func TestIconKeyIsTheFormattedKey(t *testing.T) {
	b := NewSceneBuilder(true, 0)
	for _, candidate := range []placement.Symbol{
		{IconName: "dot", IconColor: style.Color{Red: 255, Green: 128, Blue: 0, Alpha: 255}, IconOpacity: 1},
		{IconName: "a/b", IconColor: style.Color{Red: -1, Alpha: 300}, IconOpacity: 0.1},
		{IconOpacity: math.Copysign(0, -1)},
		{IconOpacity: 1e-30},
		{IconOpacity: math.NaN()},
		{IconOpacity: math.Inf(-1)},
	} {
		assert.Equal(t, fmt.Sprintf("icon/%s/%v/%g", candidate.IconName, candidate.IconColor, candidate.IconOpacity), string(b.iconKey(&candidate)))
	}
}
