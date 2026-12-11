package view

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestStyleZoomAt(t *testing.T) {
	assert.Equal(t, StyleZoom(12.53), StyleZoomAt(12.53, 0))
	assert.Equal(t, 12.5, StyleZoomAt(12.53, 0))
	assert.Equal(t, 11.5, StyleZoomAt(12.53, 1))
	assert.Equal(t, 10.5, StyleZoomAt(12.53, 2))
	assert.Zero(t, StyleZoomAt(0.5, 1))
	assert.Equal(t, 12.5, StyleZoomAt(12.53, -1))
	assert.Equal(t, StyleZoomAt(12.53, MaxCoarser), StyleZoomAt(12.53, MaxCoarser+1))
}

func TestTileStyleZooms(t *testing.T) {
	for _, test := range []struct {
		z               uint32
		coarser         int
		lowest, highest float64
	}{
		{13, 1, 13, 14}, {0, 1, 0, 1}, {14, 1, 14, 19}, {14, 0, 14, 20}, {14, 2, 14, 18}, {14, 5, 14, 18}, {19, 2, 19, 19},
	} {
		lowest, highest := TileStyleZooms(test.z, test.coarser)
		assert.Equal(t, [2]float64{test.lowest, test.highest}, [2]float64{lowest, highest}, "z%d coarser %d", test.z, test.coarser)
	}
	// The cover's tiles at every sixteenth camera zoom have style zooms in range.
	for coarser := range MaxCoarser + 1 {
		for zoom := 0.0; zoom <= maximumCameraZoom; zoom += 1.0 / 32 {
			camera := NewCamera(Coordinate{Latitude: 40.4, Longitude: -3.7}, zoom, 0, 400, 800)
			style := StyleZoomAt(camera.Zoom, coarser)
			for _, tile := range VisibleTileCoverRing(camera, coarser, 0) {
				lowest, highest := TileStyleZooms(tile.Z, coarser)
				assert.True(t, lowest <= style && style <= highest, "camera %g coarser %d: style %g outside z%d's %g-%g", zoom, coarser, style, tile.Z, lowest, highest)
			}
		}
	}
}
