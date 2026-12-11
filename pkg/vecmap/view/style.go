package view

import "math"

// StyleZoom retains the production renderer's sixteenth-zoom preparation policy.
// Camera transforms still use the unquantized zoom; callers normalize cameras.
func StyleZoom(zoom float64) float64 { return math.Round(zoom*16) / 16 }

// StyleZoomAt is the style zoom for tiles drawn coarser zoom levels below the
// camera zoom, as VisibleTileCoverAt selects them. It stays at zero below camera
// zoom coarser, where baked widths are those of camera zoom coarser.
func StyleZoomAt(zoom float64, coarser int) float64 {
	return StyleZoom(math.Max(0, zoom-float64(max(0, min(MaxCoarser, coarser)))))
}

// maximumCameraZoom is the highest zoom of a normalized Camera.
const maximumCameraZoom = 20

// TileStyleZooms are the style zooms, as StyleZoomAt gives them, of the
// cameras whose VisibleTileCoverAt selects tiles of zoom z, drawn coarser zoom
// levels below the camera zoom: z to z+1, and from the maximum source zoom up,
// z to that of the maximum camera zoom. Ring and fallback tiles can be drawn
// at other style zooms.
func TileStyleZooms(z uint32, coarser int) (lowest, highest float64) {
	lowest, highest = float64(z), StyleZoomAt(maximumCameraZoom, coarser)
	if z < maximumSourceZoom {
		highest = min(highest, lowest+1)
	}
	return lowest, max(lowest, highest)
}
