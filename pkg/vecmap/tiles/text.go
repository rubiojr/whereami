package tiles

import (
	"reflect"
	"unsafe"

	"github.com/rubiojr/whereami/pkg/vecmap/compiler"
	"github.com/rubiojr/whereami/pkg/vecmap/glyph"
)

// laidText is the text a build laid out, which a fragment built with
// ResidentGeometry keeps for the next build of its tile: layouts by request,
// with meshes for atlas. Immutable once built: builds borrowing it may run at
// once. Glyph bitmaps are borrowed from the fonts.
type laidText struct {
	fonts         unsafe.Pointer // the Assets.Fonts map it was laid out with
	unit, indexed bool           // how its meshes were built
	layouts       map[compiler.TextRequest]*glyph.PreparedLayout
	atlas         *glyph.Atlas // nil unless it holds every glyph of layouts
	bytes         uint64
}

// text lays out p's text and builds its atlas and meshes, taking what last
// laid out already: a request's layout, and with the same glyphs, the atlas
// and the layout's mesh. The output is the same as without last.
func (p *Prepared) text(assets Assets, last *laidText) (layouts, renderable map[int]*glyph.PreparedLayout, atlas *glyph.Atlas, missing []string, laid *laidText, err error) {
	laid = &laidText{fonts: reflect.ValueOf(assets.Fonts).UnsafePointer(), unit: p.options.ResidentSymbols, indexed: p.options.Indexed}
	if last != nil && (last.fonts != laid.fonts || last.unit != laid.unit || last.indexed != laid.indexed) {
		last = nil
	}
	var reuse map[compiler.TextRequest]*glyph.PreparedLayout
	if last != nil {
		reuse = last.layouts
	}
	layouts, missing, laid.layouts, err = compiler.PrepareTextLayoutsReusing(p.TextRequests(), assets.Fonts, reuse)
	if err != nil {
		return nil, nil, nil, nil, nil, err
	}
	glyphs := glyph.LayoutGlyphs(laid.layouts)
	same := last != nil && last.atlas != nil && sameKeys(glyphs, last.atlas.Positions)
	if same {
		atlas = last.atlas
	} else if atlas, err = glyph.BuildAtlas(glyphs); err != nil {
		return nil, nil, nil, nil, nil, err
	}
	build := glyph.BuildLayoutMesh
	if laid.unit {
		build = glyph.BuildUnitLayoutMesh
	}
	// Layouts of the last build keep their meshes for the same atlas. For
	// another, they are copied rather than changed: other builds may read them.
	var copies map[*glyph.PreparedLayout]*glyph.PreparedLayout
	for request, layout := range laid.layouts {
		reused := layout != nil && reuse[request] == layout
		if layout == nil || same && reused {
			continue
		}
		if reused {
			if copies == nil {
				copies = make(map[*glyph.PreparedLayout]*glyph.PreparedLayout)
			}
			copies[layout] = &glyph.PreparedLayout{TextLayout: layout.TextLayout}
			layout = copies[layout]
			laid.layouts[request] = layout
		}
		if glyph.FitsAtlas(&layout.TextLayout, atlas) {
			if layout.LayoutMesh, err = build(&layout.TextLayout, atlas, laid.indexed); err != nil {
				return nil, nil, nil, nil, nil, err
			}
		}
	}
	renderable = make(map[int]*glyph.PreparedLayout, len(layouts))
	for key, layout := range layouts {
		if copied := copies[layout]; copied != nil {
			layout = copied
			layouts[key] = layout
		}
		if len(layout.Expanded) != 0 || len(layout.Indices) != 0 {
			renderable[key] = layout
		}
	}
	if atlas != nil && len(atlas.Positions) == len(glyphs) {
		laid.atlas = atlas
	}
	laid.bytes = laid.retainedBytes()
	return layouts, renderable, atlas, missing, laid, nil
}

// sameKeys reports whether glyphs and positions have the same keys.
func sameKeys(glyphs map[glyph.Key]glyph.Glyph, positions map[glyph.Key]glyph.Rect) bool {
	if len(glyphs) != len(positions) {
		return false
	}
	for key := range glyphs {
		if _, ok := positions[key]; !ok {
			return false
		}
	}
	return true
}

// retainedBytes charges layouts, meshes and atlas as Fragment.RetainedBytes
// does. Strings are the candidates' and bitmaps the fonts'.
func (t *laidText) retainedBytes() uint64 {
	n := uint64(unsafe.Sizeof(*t))
	for request, layout := range t.layouts {
		n += uint64(unsafe.Sizeof(request) + unsafe.Sizeof(layout))
		if layout != nil {
			n += uint64(unsafe.Sizeof(*layout)) + arrayBytes(layout.Glyphs) + arrayBytes(layout.Expanded) + arrayBytes(layout.Vertices) + arrayBytes(layout.Indices)
		}
	}
	if t.atlas != nil {
		n += uint64(unsafe.Sizeof(*t.atlas)) + arrayBytes(t.atlas.Pixels) + uint64(len(t.atlas.Positions))*uint64(unsafe.Sizeof(glyph.Key{})+unsafe.Sizeof(glyph.Rect{}))
	}
	return n
}
