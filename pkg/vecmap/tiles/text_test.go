package tiles

import (
	"bytes"
	"strings"
	"sync"
	"testing"

	"github.com/rubiojr/whereami/pkg/vecmap/glyph"
	"github.com/rubiojr/whereami/pkg/vecmap/style"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func textStyle(t *testing.T) []style.CompiledLayer {
	t.Helper()
	layers, err := style.Parse([]byte(`{"version":8,"layers":[
		{"id":"land","type":"fill","source-layer":"land","paint":{"fill-color":"#203040"}},
		{"id":"fixed","type":"symbol","source-layer":"labels","layout":{"text-field":"A A","text-font":["Test"],"text-size":12}},
		{"id":"sized","type":"symbol","source-layer":"labels",
		 "layout":{"text-field":"AA","text-font":["Test"],"text-size":["interpolate",["linear"],["zoom"],2,10,6,18]}},
		{"id":"late","type":"symbol","source-layer":"labels","minzoom":4,"layout":{"text-field":"B","text-font":["Test"]}}
	]}`))
	require.NoError(t, err)
	return layers
}

func textAssets() Assets {
	assets := prepareAssets()
	assets.Fonts["Test"]['B'] = glyph.Glyph{ID: 'B', Width: 3, Height: 2, Advance: 5, Bitmap: bytes.Repeat([]byte{70}, 72)}
	return assets
}

// layoutOf returns the layout text keeps for the request with that text.
func layoutOf(t *testing.T, text *laidText, value string) *glyph.PreparedLayout {
	t.Helper()
	for request, layout := range text.layouts {
		if request.Text == value {
			require.NotNil(t, layout)
			return layout
		}
	}
	t.Fatalf("no layout for %q", value)
	return nil
}

func TestBuildsReuseTheTextOfTheLastBuild(t *testing.T) {
	for _, unit := range []bool{false, true} {
		for _, indexed := range []bool{false, true} {
			options := residentOptions(indexed, true, false)
			options.ResidentSymbols = unit
			assets := textAssets()
			// The last step lays out with other fonts.
			zooms := []float64{3, 3.5, 4, 4.5, 3, 3.25}
			requireReuseMatchesFull(t, residentPBF(), textStyle(t), options, zooms, func(zoom float64) Assets {
				if zoom == 3.25 {
					return textAssets()
				}
				return assets
			})

			source, err := Decode(residentPBF(), indexed)
			require.NoError(t, err)
			layers := textStyle(t)
			var last *laidText
			for _, zoom := range zooms {
				if zoom == 3.25 {
					assets = textAssets()
				}
				options.Zoom = zoom
				var base StableBase
				if last != nil {
					base = StableBase{origin: stableOrigin{text: last}}
				}
				p, err := PrepareSourceReusing(source, layers, options, base)
				require.NoError(t, err)
				built, err := p.BuildOwned(assets, 1<<30)
				require.NoError(t, err)
				text := built.Fragment.stable.text
				require.NotNil(t, text)
				require.NotNil(t, text.atlas)
				assert.Equal(t, text.bytes, text.retainedBytes())
				assert.Greater(t, built.Fragment.RetainedBytes(), text.bytes)
				for request, layout := range text.layouts {
					if layout != nil {
						assert.Nil(t, layout.Glyphs, "compact")
						assert.Len(t, layout.Drawn, len(strings.ReplaceAll(request.Text, " ", "")), "the glyphs it draws")
					}
				}
				if last != nil {
					fixed, lastFixed := layoutOf(t, text, "A A"), layoutOf(t, last, "A A")
					sized, lastSized := layoutOf(t, text, "AA"), layoutOf(t, last, "AA")
					assert.NotSame(t, lastSized, sized, "its size changes, zoom %g", zoom)
					switch zoom {
					case 3.5, 4.5:
						// The same glyphs: the atlas, and the layout with its mesh.
						assert.Same(t, last.atlas, text.atlas, "zoom %g", zoom)
						assert.Same(t, lastFixed, fixed, "zoom %g", zoom)
					case 4, 3:
						// B comes or goes: the layout is taken, its mesh moved
						// to a new atlas.
						assert.NotSame(t, last.atlas, text.atlas, "zoom %g", zoom)
						assert.NotSame(t, lastFixed, fixed, "zoom %g", zoom)
						assert.Same(t, &lastFixed.Drawn[0], &fixed.Drawn[0], "zoom %g", zoom)
					case 3.25:
						// Other fonts: the text is laid out again.
						assert.NotSame(t, &lastFixed.Drawn[0], &fixed.Drawn[0], "zoom %g", zoom)
						assert.Equal(t, lastFixed.Drawn, fixed.Drawn, "zoom %g", zoom)
					}
				}
				last = text
			}
		}
	}
}

func TestFragmentsKeepTextOnlyWithResidentGeometry(t *testing.T) {
	built, err := mustPrepare(t, PrepareOptions{Tile: testTile, Zoom: 3, Indexed: true}).BuildOwned(textAssets(), 1<<30)
	require.NoError(t, err)
	assert.Nil(t, built.Fragment.stable.text)
	assert.False(t, built.Fragment.StableBase().Valid())
}

func mustPrepare(t *testing.T, options PrepareOptions) *Prepared {
	t.Helper()
	p, err := Prepare(residentPBF(), textStyle(t), options)
	require.NoError(t, err)
	return p
}

// Text whose atlas lacks room for every glyph is not kept: a build with fewer
// glyphs would pack them all.
func TestTextKeepsOnlyCompleteAtlases(t *testing.T) {
	assets := textAssets()
	bitmap := bytes.Repeat([]byte{1}, (glyph.MaxDimension+2*glyph.PBFBorder)*(glyph.MaxDimension+2*glyph.PBFBorder))
	var text []rune
	for code := rune('!'); code <= '~'; code++ {
		assets.Fonts["Test"][uint32(code)] = glyph.Glyph{ID: uint32(code), Width: glyph.MaxDimension, Height: glyph.MaxDimension, Advance: 5, Bitmap: bitmap}
		text = append(text, code)
	}
	p := mustPrepare(t, PrepareOptions{Tile: testTile, Zoom: 4, Indexed: true, ResidentGeometry: true})
	p.symbols[0].Text = string(text)
	layouts, _, atlas, _, laid, err := p.text(assets, nil)
	require.NoError(t, err)
	require.NotNil(t, atlas)
	assert.Less(t, len(atlas.Positions), len(glyph.LayoutGlyphs(layouts)))
	assert.Nil(t, laid)
}

func TestSameGlyphs(t *testing.T) {
	a, b, c := glyph.Key{FontStack: "Test", ID: 'A'}, glyph.Key{FontStack: "Test", ID: 'B'}, glyph.Key{FontStack: "Test", ID: 'C'}
	positioned := func(keys ...glyph.Key) *glyph.PreparedLayout {
		layout := &glyph.PreparedLayout{}
		for _, key := range keys {
			layout.Glyphs = append(layout.Glyphs, glyph.PositionedGlyph{Key: key, Glyph: glyph.Glyph{ID: key.ID, Bitmap: []byte{1}}})
		}
		// A space, which isn't drawn.
		layout.Glyphs = append(layout.Glyphs, glyph.PositionedGlyph{Key: glyph.Key{FontStack: "Test", ID: ' '}})
		return layout
	}
	taken := []takenLayout{{"Test", &glyph.PreparedLayout{Drawn: []uint32{'A'}}}}
	atlas := func(keys ...glyph.Key) *glyph.Atlas {
		positions := map[glyph.Key]glyph.Rect{}
		for _, key := range keys {
			positions[key] = glyph.Rect{}
		}
		return &glyph.Atlas{Positions: positions}
	}
	for _, test := range []struct {
		name  string
		taken []takenLayout
		fresh []*glyph.PreparedLayout
		atlas *glyph.Atlas
		same  bool
	}{
		{"taken", taken, nil, atlas(a), true},
		{"laid out", nil, []*glyph.PreparedLayout{positioned(a)}, atlas(a), true},
		{"a glyph comes", taken, []*glyph.PreparedLayout{positioned(b)}, atlas(a), false},
		{"a glyph goes", taken, nil, atlas(a, b), false},
		{"one comes as another goes", taken, []*glyph.PreparedLayout{positioned(c)}, atlas(a, b), false},
		{"nothing", nil, nil, atlas(a), false},
	} {
		assert.Equal(t, test.same, sameGlyphs(test.taken, test.fresh, test.atlas), test.name)
	}
}

// Builds borrowing one fragment's text at once read it only.
func TestBuildsShareTextConcurrently(t *testing.T) {
	assets := textAssets()
	options := residentOptions(true, true, false)
	source, err := Decode(residentPBF(), true)
	require.NoError(t, err)
	layers := textStyle(t)
	options.Zoom = 3.5
	p, err := PrepareSource(source, layers, options)
	require.NoError(t, err)
	built, err := p.BuildOwned(assets, 1<<30)
	require.NoError(t, err)
	base := built.Fragment.StableBase()
	var group sync.WaitGroup
	for _, zoom := range []float64{3, 3.75, 4, 4.5} {
		group.Go(func() {
			o := options
			o.Zoom = zoom
			p, err := PrepareSourceReusing(source, layers, o, base)
			assert.NoError(t, err)
			_, err = p.BuildOwned(assets, 1<<30)
			assert.NoError(t, err)
		})
	}
	group.Wait()
}
