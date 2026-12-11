package tiles

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/rubiojr/whereami/pkg/vecmap/compiler"
	"github.com/rubiojr/whereami/pkg/vecmap/fixture"
	"github.com/rubiojr/whereami/pkg/vecmap/glyph"
	"github.com/rubiojr/whereami/pkg/vecmap/liberty"
	"github.com/rubiojr/whereami/pkg/vecmap/scene"
	"github.com/rubiojr/whereami/pkg/vecmap/sprite"
	"github.com/rubiojr/whereami/pkg/vecmap/style"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// requireReuseMatchesFull prepares and builds data at each zoom twice, in full
// and borrowing the previous zoom's reused build, and requires identical
// output. It reports which zooms borrowed.
func requireReuseMatchesFull(t *testing.T, data []byte, layers []style.CompiledLayer, options PrepareOptions, zooms []float64, assets func(zoom float64) Assets) []bool {
	t.Helper()
	source, err := Decode(data, options.Indexed)
	require.NoError(t, err)
	var base StableBase
	borrowed := make([]bool, len(zooms))
	for i, zoom := range zooms {
		options.Zoom = zoom
		assets := assets(zoom)
		full, err := PrepareSource(source, layers, options)
		require.NoError(t, err)
		want, err := full.BuildOwned(assets, 1<<30)
		require.NoError(t, err)
		reused, err := PrepareSourceReusing(source, layers, options, base)
		require.NoError(t, err)
		text := textValues(base.origin.text)
		got, err := reused.BuildOwned(assets, 1<<30)
		require.NoError(t, err)
		require.Equal(t, text, textValues(base.origin.text), "the build leaves the base's text as it was, zoom %g", zoom)
		require.Equal(t, want.Fragment.Scene, got.Fragment.Scene, "zoom %g", zoom)
		require.Equal(t, want.Fragment.Draws, got.Fragment.Draws, "zoom %g", zoom)
		require.Equal(t, want.Fragment.Symbols, got.Fragment.Symbols, "zoom %g", zoom)
		require.Equal(t, want.MissingFonts, got.MissingFonts)
		require.Equal(t, want.Limits, got.Limits)
		require.Equal(t, want.Fragment.stable, got.Fragment.stable, "the plan a later build borrows, zoom %g", zoom)
		require.False(t, want.Borrowed)
		assert.True(t, !got.Borrowed || reused.Borrowed())
		if borrowed[i] = got.Borrowed; borrowed[i] {
			// The fragment shares the base's buffers rather than copies.
			mesh := fragmentMesh(got.Fragment, compiler.StableMesh)
			require.NotNil(t, mesh)
			for _, pair := range [][2]int{{len(base.mesh.Vertices), len(mesh.Vertices)}, {len(base.mesh.Offsets), len(mesh.Offsets)}, {len(base.mesh.Positions), len(mesh.Positions)}} {
				require.Equal(t, pair[0], pair[1])
			}
			if len(mesh.Vertices) > 0 {
				assert.Same(t, &base.mesh.Vertices[0], &mesh.Vertices[0])
			}
			if len(mesh.Positions) > 0 {
				assert.Same(t, &base.mesh.Positions[0], &mesh.Positions[0])
			}
		}
		base = got.Fragment.StableBase()
		require.True(t, base.Valid(), "zoom %g", zoom)
	}
	return borrowed
}

func residentOptions(indexed, compact, dashes bool) PrepareOptions {
	return PrepareOptions{Tile: testTile, Indexed: indexed, ResidentGeometry: true, ResidentSymbols: true, ResidentDashes: dashes, CompactVertices: compact}
}

// constantAssets is one snapshot of prepareAssets, as a producer passes it.
func constantAssets() func(float64) Assets {
	assets := prepareAssets()
	return func(float64) Assets { return assets }
}

// textValues copies the layouts and atlas of text, which builds borrowing
// it must leave as they are.
func textValues(text *laidText) map[any]any {
	if text == nil {
		return nil
	}
	values := map[any]any{}
	for request, layout := range text.layouts {
		if layout != nil {
			values[request] = *layout
		}
	}
	if text.atlas != nil {
		values["atlas"] = *text.atlas
	}
	return values
}

func TestReuseStableMatchesFullBuild(t *testing.T) {
	zooms := []float64{3, 3.0625, 3.125, 4, 3.0625, 5, 2.5}
	for _, indexed := range []bool{false, true} {
		for _, compact := range []bool{false, true} {
			for _, dashes := range []bool{false, true} {
				for _, packed := range []bool{false, true} {
					options := residentOptions(indexed, compact, dashes)
					options.PackedVertices = packed
					options.PackedSymbols, options.ShortIndices = packed, indexed && packed
					borrowed := requireReuseMatchesFull(t, residentPBF(), residentStyle(t), options, zooms, constantAssets())
					assert.Equal(t, []bool{false, true, true, true, true, true, true}, borrowed, "indexed %t compact %t dashes %t packed %t", indexed, compact, dashes, packed)
				}
			}
		}
	}
}

// styleWith is residentStyle with one more layer before the labels.
func styleWith(t *testing.T, layer string) []style.CompiledLayer {
	t.Helper()
	layers, err := style.Parse([]byte(`{"version":8,"layers":[
		{"id":"background","type":"background","paint":{"background-color":"white"}},
		{"id":"land","type":"fill","source-layer":"land","paint":{"fill-color":"#203040","fill-outline-color":"#000000"}},
		{"id":"casing","type":"line","source-layer":"roads","layout":{"line-cap":"round","line-join":"round"},
		 "paint":{"line-color":"#888888","line-width":["interpolate",["linear"],["zoom"],2,2,6,10]}},
		` + layer + `,
		{"id":"labels","type":"symbol","source-layer":"labels","layout":{"text-field":"A","text-font":["Test"]}}
	]}`))
	require.NoError(t, err)
	return layers
}

func TestReuseStableFallsBackWhenStableGeometryChanges(t *testing.T) {
	zooms := []float64{3, 3.5, 4, 4.5, 3.5}
	for name, test := range map[string]struct {
		layer  string
		assets func(float64) Assets
		want   []bool
	}{
		// A batch that paint hides packs nothing, so the mesh changes.
		"opacity reaches zero": {layer: `{"id":"water","type":"fill","source-layer":"land","paint":{"fill-color":"#0000ff","fill-opacity":["step",["zoom"],1,4,0]}}`,
			want: []bool{false, true, false, true, false}},
		"layer becomes visible": {layer: `{"id":"water","type":"fill","source-layer":"land","minzoom":4,"paint":{"fill-color":"#0000ff"}}`,
			want: []bool{false, true, false, true, false}},
		// An offset line is baked into the dynamic mesh instead.
		"line gains an offset": {layer: `{"id":"edge","type":"line","source-layer":"roads","paint":{"line-color":"#ff0000","line-offset":["step",["zoom"],0,4,2]}}`,
			want: []bool{false, true, false, true, false}},
		"pattern sprite goes missing": {layer: `{"id":"dots","type":"fill","source-layer":"land","paint":{"fill-pattern":"dots"}}`,
			assets: func(zoom float64) Assets {
				assets := prepareAssets()
				if zoom >= 4 {
					sprites := assets.Sprite
					assets.Sprite = func(name string, color style.Color, opacity float64) (sprite.Image, bool) {
						if name == "dots" {
							return sprite.Image{}, false
						}
						return sprites(name, color, opacity)
					}
				}
				return assets
			},
			want: []bool{false, true, false, true, false}},
	} {
		t.Run(name, func(t *testing.T) {
			assets := test.assets
			if assets == nil {
				assets = constantAssets()
			}
			for _, indexed := range []bool{false, true} {
				borrowed := requireReuseMatchesFull(t, residentPBF(), styleWith(t, test.layer), residentOptions(indexed, true, true), zooms, assets)
				assert.Equal(t, test.want, borrowed)
			}
		})
	}
}

// Lines the paint hides at one style zoom of the tile (3 to 4 at z3), and
// shows at another, pack undrawn: preparations on both sides borrow.
func TestReuseStableBorrowsAcrossLinesThePaintHides(t *testing.T) {
	for name, test := range map[string]struct {
		layer string
		want  []bool
	}{
		"width":          {layer: `{"id":"rails","type":"line","source-layer":"roads","paint":{"line-color":"#222222","line-width":["step",["zoom"],0,3.5,2]}}`, want: []bool{false, true, true, true, true}},
		"dashed opacity": {layer: `{"id":"tracks","type":"line","source-layer":"roads","paint":{"line-opacity":["step",["zoom"],0,3.5,1],"line-width":2,"line-dasharray":[2,1]}}`, want: []bool{false, true, true, true, true}},
		// Beyond the zooms the tile is drawn at, nothing is packed hidden.
		"beyond the tile": {layer: `{"id":"late","type":"line","source-layer":"roads","paint":{"line-color":"#222222","line-width":["step",["zoom"],0,4.25,2]}}`, want: []bool{false, true, true, true, false}},
	} {
		t.Run(name, func(t *testing.T) {
			for _, indexed := range []bool{false, true} {
				borrowed := requireReuseMatchesFull(t, residentPBF(), styleWith(t, test.layer), residentOptions(indexed, true, true), []float64{3, 3.5, 3.25, 4, 4.5}, constantAssets())
				assert.Equal(t, test.want, borrowed, "indexed %t", indexed)
			}
		})
	}
}

func TestReuseStableNeedsTheSameInputs(t *testing.T) {
	layers := residentStyle(t)
	options := residentOptions(true, true, true)
	options.Zoom = 3
	source, err := Decode(residentPBF(), true)
	require.NoError(t, err)
	p, err := PrepareSource(source, layers, options)
	require.NoError(t, err)
	built, err := p.BuildOwned(prepareAssets(), 1<<20)
	require.NoError(t, err)
	base := built.Fragment.StableBase()
	require.True(t, base.Valid())
	options.Zoom = 3.0625
	other, err := Decode(residentPBF(), true)
	require.NoError(t, err)
	changed := options
	changed.TriangleLimit = 1000
	for name, prepare := range map[string]func() (*Prepared, error){
		"same inputs":    func() (*Prepared, error) { return PrepareSourceReusing(source, layers, options, base) },
		"another decode": func() (*Prepared, error) { return PrepareSourceReusing(other, layers, options, base) },
		"other layers":   func() (*Prepared, error) { return PrepareSourceReusing(source, residentStyle(t), options, base) },
		"other options":  func() (*Prepared, error) { return PrepareSourceReusing(source, layers, changed, base) },
		"no base":        func() (*Prepared, error) { return PrepareSourceReusing(source, layers, options, StableBase{}) },
		"not resident": func() (*Prepared, error) {
			return PrepareSourceReusing(source, layers, PrepareOptions{Tile: testTile, Zoom: 3, Indexed: true}, base)
		},
		"invalid options": func() (*Prepared, error) {
			return PrepareSourceReusing(source, layers, PrepareOptions{Tile: testTile, Zoom: -1, Indexed: true}, base)
		},
	} {
		p, err := prepare()
		if name == "invalid options" {
			assert.ErrorIs(t, err, ErrInput)
			continue
		}
		require.NoError(t, err, name)
		assert.Equal(t, name == "same inputs", p.Borrowed(), name)
	}
	assert.False(t, (&Fragment{Scene: &scene.Scene{}}).StableBase().Valid())
	assert.False(t, (*Fragment)(nil).StableBase().Valid())
	unsplit, err := PrepareSource(source, layers, PrepareOptions{Tile: testTile, Zoom: 3, Indexed: true})
	require.NoError(t, err)
	unsplitBuilt, err := unsplit.BuildOwned(prepareAssets(), 1<<20)
	require.NoError(t, err)
	assert.False(t, unsplitBuilt.Fragment.StableBase().Valid(), "a single-mesh fragment has nothing to borrow")
}

func TestReuseStableOnPinnedTile(t *testing.T) {
	path := os.Getenv("WHEREAMI_VECTOR_TILE_FIXTURE")
	if path == "" {
		t.Skip("set the pinned tile fixture environment variable")
	}
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	layers, err := liberty.Layers()
	require.NoError(t, err)
	assets := func(float64) Assets {
		return Assets{Sprite: liberty.Sprite, SpriteEntry: liberty.SpriteEntry, FallbackEligible: glyph.LegacyFallbackEligible}
	}
	for _, coarser := range []int{0, 1} {
		// Coarser 1 also packs its vertices, symbols and indices.
		options := PrepareOptions{Tile: fixture.Tile(), Coarser: coarser, Indexed: true, ResidentGeometry: true, ResidentSymbols: true, ResidentDashes: true, CompactVertices: true,
			PackedVertices: coarser == 1, PackedSymbols: coarser == 1, ShortIndices: coarser == 1}
		var zooms []float64
		for k := range 16 {
			zooms = append(zooms, 8.5+float64(k)/16)
		}
		borrowed := requireReuseMatchesFull(t, data, layers, options, zooms, assets)
		assert.Equal(t, strings.Repeat("x", len(zooms)-1), strings.Repeat("x", count(borrowed)), "coarser %d borrows at every step: %v", coarser, borrowed)
	}
}

func count(values []bool) int {
	n := 0
	for _, value := range values {
		if value {
			n++
		}
	}
	return n
}

// TestCandidatesFollowFromTheLastPreparation marks the candidates of a base
// to tell which a preparation takes from it: those of point layers the base
// evaluated in full.
func TestCandidatesFollowFromTheLastPreparation(t *testing.T) {
	layers, err := style.Parse([]byte(`{"version":8,"layers":[
		{"id":"land","type":"fill","source-layer":"land","paint":{"fill-color":"#203040"}},
		{"id":"water","type":"fill","source-layer":"land","paint":{"fill-color":"#0000ff","fill-opacity":["step",["zoom"],1,3.75,0]}},
		{"id":"names","type":"symbol","source-layer":"roads","layout":{"text-field":"R","text-font":["Test"],"symbol-placement":"line"}},
		{"id":"late","type":"symbol","source-layer":"labels","minzoom":3.25,"layout":{"text-field":"L","text-font":["Test"]}},
		{"id":"labels","type":"symbol","source-layer":"labels",
		 "layout":{"text-field":"A","text-font":["Test"],"text-size":["step",["zoom"],12,3.25,14,3.75,12]}}
	]}`))
	require.NoError(t, err)
	options := residentOptions(true, true, true)
	zooms := []float64{3, 3.5, 4, 3.5}
	requireReuseMatchesFull(t, residentPBF(), layers, options, zooms, constantAssets())

	source, err := Decode(residentPBF(), true)
	require.NoError(t, err)
	borrowed := map[float64]bool{}
	reusing := func(base StableBase, zoom float64, candidateLimit int) map[string]string {
		o := options
		o.Zoom, o.CandidateLimit = zoom, candidateLimit
		p, err := PrepareSourceReusing(source, layers, o, base)
		require.NoError(t, err)
		borrowed[zoom] = p.Borrowed()
		texts := map[string]string{}
		for _, candidate := range p.symbols {
			texts[candidate.LayerID] = candidate.Text
		}
		return texts
	}
	marked := func(zoom float64, candidateLimit int) StableBase {
		o := options
		o.Zoom, o.CandidateLimit = zoom, candidateLimit
		p, err := PrepareSource(source, layers, o)
		require.NoError(t, err)
		built, err := p.BuildOwned(prepareAssets(), 1<<30)
		require.NoError(t, err)
		base := built.Fragment.StableBase()
		base.origin.symbols = slices.Clone(base.origin.symbols)
		for i := range base.origin.symbols {
			base.origin.symbols[i].Candidate.Text = "base"
		}
		return base
	}
	assert.Equal(t, map[string]string{"names": "R", "late": "L", "labels": "base"}, reusing(marked(3, 0), 3.5, 0),
		"line labels are placed again, and the late layer is new")
	assert.Equal(t, map[string]string{"names": "R", "late": "base", "labels": "base"}, reusing(marked(3.5, 0), 4, 0),
		"even when the water's mesh changes")
	assert.Equal(t, map[float64]bool{3.5: true, 4: false}, borrowed)
	// Past the limit, the line labels lose their candidates: the base has
	// all of the others only.
	trimmed := marked(3.5, 2)
	assert.Equal(t, []int{layers[3].Order, layers[4].Order}, trimmed.origin.complete)
	assert.Equal(t, map[string]string{"late": "base", "labels": "base"}, reusing(trimmed, 4, 2))
	assert.Equal(t, map[string]string{"names": "R", "late": "L", "labels": "A"}, reusing(StableBase{}, 4, 0))
}

// firstSymbol is the address of a mesh's first symbol vertex.
func firstSymbol(mesh *scene.Mesh) any {
	switch {
	case mesh == nil:
		return nil
	case len(mesh.PackedSymbols) > 0:
		return &mesh.PackedSymbols[0]
	case len(mesh.Vertices) > 0:
		return &mesh.Vertices[0]
	}
	return nil
}

func TestBuildsBorrowTheLastSymbolMesh(t *testing.T) {
	layers, err := style.Parse([]byte(`{"version":8,"layers":[
		{"id":"land","type":"fill","source-layer":"land","paint":{"fill-color":"#203040"}},
		{"id":"water","type":"fill","source-layer":"land","paint":{"fill-color":"#0000ff","fill-opacity":["step",["zoom"],1,3.75,0]}},
		{"id":"names","type":"symbol","source-layer":"roads","layout":{"text-field":"A","text-font":["Test"],"symbol-placement":"line"}},
		{"id":"late","type":"symbol","source-layer":"labels","minzoom":3.25,"layout":{"text-field":"A","text-font":["Test"]}},
		{"id":"labels","type":"symbol","source-layer":"labels",
		 "layout":{"text-field":"A","text-font":["Test"],"icon-image":"dot","text-size":["step",["zoom"],12,3.25,14,3.75,12],
		           "icon-size":["step",["zoom"],1,3.75,2]}}
	]}`))
	require.NoError(t, err)
	zooms := []float64{3, 3.5, 4, 3.5}
	for _, packed := range []bool{false, true} {
		options := residentOptions(true, true, true)
		options.PackedSymbols, options.ShortIndices = packed, packed
		requireReuseMatchesFull(t, residentPBF(), layers, options, zooms, constantAssets())

		source, err := Decode(residentPBF(), true)
		require.NoError(t, err)
		assets := prepareAssets()
		var base StableBase
		var shared, stable []bool
		for _, zoom := range zooms {
			o := options
			o.Zoom = zoom
			p, err := PrepareSourceReusing(source, layers, o, base)
			require.NoError(t, err)
			built, err := p.BuildOwned(assets, 1<<30)
			require.NoError(t, err)
			f := built.Fragment
			mesh := fragmentMesh(f, compiler.SymbolMesh)
			require.NotNil(t, firstSymbol(mesh))
			shared = append(shared, base.symbols != nil && firstSymbol(&base.symbols.mesh) == firstSymbol(mesh))
			stable = append(stable, built.Borrowed)
			lines := 0
			for i, drawn := range f.Draws {
				if drawn.Layer == layers[2].Order {
					assert.Equal(t, uint64(compiler.DynamicMesh), f.Scene.Draws[i].Mesh, "line labels move with the zoom")
					lines++
				}
			}
			assert.Positive(t, lines)
			require.NotNil(t, f.stable.symbolPlan)
			without := *f
			without.stable.symbolPlan = nil
			assert.Equal(t, f.stable.symbolPlan.RetainedBytes(), f.RetainedBytes()-without.RetainedBytes())
			base = f.StableBase()
		}
		// The late layer's labels are new at 3.5; the sizes of the others
		// change at 4, which only their draws carry, and their mesh is
		// borrowed though the water's isn't.
		assert.Equal(t, []bool{false, false, true, true}, shared, "packed %t", packed)
		assert.Equal(t, []bool{false, true, false, false}, stable)
	}
	// A build that finds a pattern sprite gone prepares in full, and still
	// borrows the symbol mesh.
	patterned, err := style.Parse([]byte(`{"version":8,"layers":[
		{"id":"dots","type":"fill","source-layer":"land","paint":{"fill-pattern":"dots"}},
		{"id":"labels","type":"symbol","source-layer":"labels","layout":{"text-field":"A","text-font":["Test"],"icon-image":"dot"}}]}`))
	require.NoError(t, err)
	source, err := Decode(residentPBF(), true)
	require.NoError(t, err)
	var base StableBase
	var shared, stable []bool
	for _, zoom := range []float64{3, 3.5, 4} {
		assets := prepareAssets()
		if zoom >= 4 {
			sprites := assets.Sprite
			assets.Sprite = func(name string, color style.Color, opacity float64) (sprite.Image, bool) {
				if name == "dots" {
					return sprite.Image{}, false
				}
				return sprites(name, color, opacity)
			}
		}
		o := residentOptions(true, true, true)
		o.Zoom = zoom
		p, err := PrepareSourceReusing(source, patterned, o, base)
		require.NoError(t, err)
		built, err := p.BuildOwned(assets, 1<<30)
		require.NoError(t, err)
		shared = append(shared, base.symbols != nil && firstSymbol(&base.symbols.mesh) == firstSymbol(fragmentMesh(built.Fragment, compiler.SymbolMesh)))
		stable = append(stable, built.Borrowed)
		base = built.Fragment.StableBase()
	}
	assert.Equal(t, []bool{false, true, true}, shared)
	assert.Equal(t, []bool{false, true, false}, stable)

	// Icons without text keep a plan too.
	icons, err := style.Parse([]byte(`{"version":8,"layers":[
		{"id":"land","type":"fill","source-layer":"land","paint":{"fill-color":"#203040"}},
		{"id":"icons","type":"symbol","source-layer":"labels","layout":{"icon-image":"dot","icon-size":["step",["zoom"],1,3.25,2]}}]}`))
	require.NoError(t, err)
	base = StableBase{}
	shared = nil
	for _, zoom := range []float64{3, 3.5} {
		o := residentOptions(true, true, true)
		o.Zoom = zoom
		p, err := PrepareSourceReusing(source, icons, o, base)
		require.NoError(t, err)
		built, err := p.BuildOwned(prepareAssets(), 1<<30)
		require.NoError(t, err)
		require.Nil(t, built.Fragment.stable.text)
		shared = append(shared, base.symbols != nil && firstSymbol(&base.symbols.mesh) == firstSymbol(fragmentMesh(built.Fragment, compiler.SymbolMesh)))
		base = built.Fragment.StableBase()
	}
	assert.Equal(t, []bool{false, true}, shared)

	// A symbol mesh comes with a StableMesh to borrow.
	labels, err := style.Parse([]byte(`{"version":8,"layers":[
		{"id":"labels","type":"symbol","source-layer":"labels","layout":{"text-field":"A","text-font":["Test"]}}]}`))
	require.NoError(t, err)
	options := residentOptions(true, true, true)
	options.Zoom = 3
	p, err := Prepare(residentPBF(), labels, options)
	require.NoError(t, err)
	built, err := p.BuildOwned(prepareAssets(), 1<<30)
	require.NoError(t, err)
	require.NotNil(t, fragmentMesh(built.Fragment, compiler.SymbolMesh))
	require.Nil(t, fragmentMesh(built.Fragment, compiler.StableMesh))
	assert.Equal(t, StableBase{}, built.Fragment.StableBase())
}
