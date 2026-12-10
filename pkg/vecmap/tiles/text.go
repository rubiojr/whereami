package tiles

import (
	"reflect"
	"unsafe"

	"github.com/rubiojr/whereami/pkg/vecmap/compiler"
	"github.com/rubiojr/whereami/pkg/vecmap/glyph"
)

// laidText is the text a build laid out, which a fragment built with
// ResidentGeometry keeps for the next build of its tile: layouts by request,
// with meshes for atlas, which holds every glyph they draw. The layouts are
// compact: they keep the IDs of their glyphs, in Drawn, not the glyphs, which
// copy each glyph's metrics. Immutable once built: builds borrowing it may run
// at once.
type laidText struct {
	fonts         unsafe.Pointer // the Assets.Fonts map it was laid out with
	unit, indexed bool           // how its meshes were built
	layouts       map[compiler.TextRequest]*glyph.PreparedLayout
	atlas         *glyph.Atlas
	bytes         uint64
}

// text lays out p's text and builds its atlas and meshes, taking what last
// laid out: a request's layout with its mesh, and with the same glyphs, the
// atlas. The output is the same as without last. With ResidentGeometry, it
// returns the text to keep, if the atlas holds every glyph.
func (p *Prepared) text(assets Assets, last *laidText) (layouts, renderable map[int]*glyph.PreparedLayout, atlas *glyph.Atlas, missing []string, laid *laidText, err error) {
	fonts := reflect.ValueOf(assets.Fonts).UnsafePointer()
	unit, indexed := p.options.ResidentSymbols, p.options.Indexed
	var reuse map[compiler.TextRequest]*glyph.PreparedLayout
	if last != nil && last.fonts == fonts && last.unit == unit && last.indexed == indexed {
		reuse = last.layouts
	}
	layouts, missing, laidOut, err := compiler.PrepareTextLayoutsReusing(p.TextRequests(), assets.Fonts, reuse)
	if err != nil {
		return nil, nil, nil, nil, nil, err
	}
	var taken []takenLayout           // from last, compact
	var fresh []*glyph.PreparedLayout // laid out here
	positioned := 0
	for request, layout := range laidOut {
		switch {
		case layout == nil:
		case reuse[request] == layout:
			taken = append(taken, takenLayout{request.FontStack, layout})
		default:
			fresh = append(fresh, layout)
			positioned += len(layout.Glyphs)
		}
	}
	same := reuse != nil && sameGlyphs(taken, fresh, last.atlas)
	complete := same
	if same {
		atlas = last.atlas
	} else {
		glyphs := glyph.LayoutGlyphs(laidOut) // of fresh layouts
		for _, t := range taken {
			for _, id := range t.layout.Drawn {
				glyphs[glyph.Key{FontStack: t.fontStack, ID: id}] = assets.Fonts[t.fontStack][id]
			}
		}
		if atlas, err = glyph.BuildAtlas(glyphs); err != nil {
			return nil, nil, nil, nil, nil, err
		}
		complete = atlas != nil && len(atlas.Positions) == len(glyphs)
	}
	build := glyph.BuildLayoutMesh
	if unit {
		build = glyph.BuildUnitLayoutMesh
	}
	for _, layout := range fresh {
		if glyph.FitsAtlas(&layout.TextLayout, atlas) {
			if layout.LayoutMesh, err = build(&layout.TextLayout, atlas, indexed); err != nil {
				return nil, nil, nil, nil, nil, err
			}
		}
	}
	// For another atlas, layouts taken from last are copied with their meshes
	// moved to it rather than changed: other builds may read them.
	var moved map[*glyph.PreparedLayout]*glyph.PreparedLayout
	if !same && len(taken) > 0 {
		moved = make(map[*glyph.PreparedLayout]*glyph.PreparedLayout, len(taken))
		for _, t := range taken {
			copied := &glyph.PreparedLayout{TextLayout: t.layout.TextLayout, Drawn: t.layout.Drawn}
			if holds(atlas, t.fontStack, t.layout.Drawn) {
				if copied.LayoutMesh, err = glyph.RetextureLayoutMesh(t.layout.LayoutMesh, t.fontStack, t.layout.Drawn, atlas); err != nil {
					return nil, nil, nil, nil, nil, err
				}
			}
			moved[t.layout] = copied
		}
		for request, layout := range laidOut {
			if copied := moved[layout]; copied != nil {
				laidOut[request] = copied
			}
		}
	}
	renderable = make(map[int]*glyph.PreparedLayout, len(layouts))
	for key, layout := range layouts {
		if copied := moved[layout]; copied != nil {
			layout = copied
			layouts[key] = layout
		}
		if len(layout.Expanded) != 0 || len(layout.Indices) != 0 {
			renderable[key] = layout
		}
	}
	if complete && p.plan != nil {
		compact(fresh, positioned)
		laid = &laidText{fonts: fonts, unit: unit, indexed: indexed, layouts: laidOut, atlas: atlas}
		laid.bytes = laid.retainedBytes()
	}
	return layouts, renderable, atlas, missing, laid, nil
}

// takenLayout is a compact layout taken from the last build, with the font
// stack of its glyphs.
type takenLayout struct {
	fontStack string
	layout    *glyph.PreparedLayout
}

// sameGlyphs reports whether taken and fresh layouts draw the glyphs of
// atlas, which holds those of the last build's layouts.
func sameGlyphs(taken []takenLayout, fresh []*glyph.PreparedLayout, atlas *glyph.Atlas) bool {
	drawn := make(map[glyph.Key]struct{}, len(atlas.Positions))
	for _, layout := range fresh {
		for _, positioned := range layout.Glyphs {
			if len(positioned.Glyph.Bitmap) == 0 {
				continue
			}
			if _, ok := atlas.Positions[positioned.Key]; !ok {
				return false
			}
			drawn[positioned.Key] = struct{}{}
		}
	}
	for _, t := range taken {
		for _, id := range t.layout.Drawn {
			drawn[glyph.Key{FontStack: t.fontStack, ID: id}] = struct{}{}
		}
	}
	return len(drawn) == len(atlas.Positions)
}

// holds reports whether atlas holds the glyphs of drawn, in fontStack.
func holds(atlas *glyph.Atlas, fontStack string, drawn []uint32) bool {
	for _, id := range drawn {
		if _, ok := atlas.Positions[glyph.Key{FontStack: fontStack, ID: id}]; !ok {
			return false
		}
	}
	return true
}

// compact drops the positioned glyphs of layouts, which hold that many,
// keeping in Drawn the IDs of those with bitmaps: those their meshes draw.
func compact(layouts []*glyph.PreparedLayout, positioned int) {
	ids := make([]uint32, 0, positioned)
	for _, layout := range layouts {
		start := len(ids)
		for _, g := range layout.Glyphs {
			if len(g.Glyph.Bitmap) > 0 {
				ids = append(ids, g.Key.ID)
			}
		}
		layout.Drawn, layout.Glyphs = ids[start:len(ids):len(ids)], nil
	}
}

// retainedBytes charges layouts, meshes and atlas as Fragment.RetainedBytes
// does. Strings are the candidates'.
func (t *laidText) retainedBytes() uint64 {
	n := uint64(unsafe.Sizeof(*t))
	for request, layout := range t.layouts {
		n += uint64(unsafe.Sizeof(request) + unsafe.Sizeof(layout))
		if layout != nil {
			n += uint64(unsafe.Sizeof(*layout)) + arrayBytes(layout.Drawn) + arrayBytes(layout.Expanded) + arrayBytes(layout.Vertices) + arrayBytes(layout.Indices)
		}
	}
	if t.atlas != nil {
		n += uint64(unsafe.Sizeof(*t.atlas)) + arrayBytes(t.atlas.Pixels) + uint64(len(t.atlas.Positions))*uint64(unsafe.Sizeof(glyph.Key{})+unsafe.Sizeof(glyph.Rect{}))
	}
	return n
}
