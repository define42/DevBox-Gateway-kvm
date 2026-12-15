package encoder

import (
	"github.com/define42/DevBox-Gateway-kvm/pkg/h264/api"
	"github.com/define42/DevBox-Gateway-kvm/pkg/h264/internal/common"
)

const (
	// Small shifts already work well with spatial and temporal prediction.
	minScrollPixels = 48
	maxScrollPixels = 320
)

// prepareScroll runs on the caller before slice workers start. The VAA reference
// check has already established that these are consecutive original pictures.
// A match only guides the search. It never certifies a skip or changes damage.
func (ctx *sWelsEncCtx) prepareScroll(current, previous []byte, stride int) {
	s := &ctx.unchanged
	s.scrollY = 0
	blocks := len(s.macroblocks)
	if blocks == 0 || s.changed*32 < blocks {
		return // sparse desktop edits
	}
	limit := scrollLimit(ctx.pSvcParam.SSpatialLayers[0].UiLevelIdc)
	dense := s.changed*4 >= blocks*3
	dy := detectScroll(current, previous, int(s.width), int(s.height), stride, limit, dense)
	if dy == 0 {
		return
	}
	// The predictor and the chosen vector can point in opposite directions.
	// Allow one integer diamond step plus fractional refinement on both ends.
	// Grow once on the first scroll, keeping ordinary camera search unchanged.
	radius := 2 * (int32(limit) + 2)
	if ctx.iMvdCostTableSize < 4*radius {
		ctx.initMvdCosts(radius)
	}
	s.scrollY = dy
}

func scrollLimit(level api.ELevelIdc) int {
	for _, l := range common.G_ksLevelLimits {
		if l.UiLevelIdc == level {
			// The level bounds are in quarter pixels. Reserve seven units for
			// the last diamond step and half/quarter-pixel refinement.
			return min(maxScrollPixels, (min(-int(l.IMinVmv), int(l.IMaxVmv))-7)/4)
		}
	}
	return 0
}

// detectScroll compares short luma signatures in vertical strips. Each
// textured sample votes only for an unambiguous offset in the previous picture.
// Small offsets also compete so that repeated patterns cannot turn a small
// movement into a large one. No source pixels survive this call.
func detectScroll(current, previous []byte, width, height, stride, limit int, dense bool) int16 {
	const strips, maxRows = 8, 4096
	if width < 256 || height < 256 || height > maxRows || stride < width ||
		limit < minScrollPixels || limit > maxScrollPixels ||
		(len(current)-width)/stride < height-1 || (len(previous)-width)/stride < height-1 {
		return 0
	}
	var votes [2*maxScrollPixels + 1]int
	var ref [maxRows]uint32
	samples := 0
	step := width / (4 * strips)
	// Inspect at most about 96 rows per strip on tall displays. When most
	// blocks change (usually video), just sample two interior strips. A
	// full-screen scroll can still win without scanning the entire desktop.
	rowStep := max(13, (height/96)|1)
	first, gap := 0, 1
	if dense {
		first, gap = 2, 3
	}
	for strip := first; strip < strips; strip += gap {
		x := 4*strip*step + step/2
		indexed := false
		for row := (8 + 5*strip) % rowStep; row < height; row += rowStep {
			sig := scrollSignature(current[row*stride+x:], step)
			if sig == uint32(byte(sig))*0x01010101 || sig == scrollSignature(previous[row*stride+x:], step) {
				continue
			}
			// A stationary sidebar needs no search or per-row reference index.
			if !indexed {
				for r := range height {
					ref[r] = scrollSignature(previous[r*stride+x:], step)
				}
				indexed = true
			}
			samples++
			match := -1
			for r, end := max(0, row-limit), min(height, row+limit+1); r < end; r++ {
				if ref[r] == sig {
					if match >= 0 {
						match = -1
						break
					}
					match = r
				}
			}
			if match >= 0 {
				votes[maxScrollPixels+match-row]++
			}
		}
	}
	best, second, dy := 0, 0, 0
	for i, n := range votes {
		if n > best {
			second, best, dy = best, n, i-maxScrollPixels
		} else if n > second {
			second = n
		}
	}
	// Require a dozen independent matches, at least one eighth of all
	// changed probes (unmatched text rows can repeat), and a clear winner.
	if best < 12 || best*8 < samples || best < 2*second || (dy > -minScrollPixels && dy < minScrollPixels) {
		return 0
	}
	return int16(dy)
}

func scrollSignature(line []byte, step int) uint32 {
	return uint32(line[0]) | uint32(line[step])<<8 | uint32(line[2*step])<<16 | uint32(line[3*step])<<24
}

// Only widen the vertical window toward a complete, in-picture reference
// block. The ordinary horizontal bounds and newly exposed rows are unchanged.
func (s *SSlice) setScrollCandidate(dy int16, mbY, mbHeight int32) {
	y := mbY*16 + int32(dy)
	if y < 0 || y+16 > mbHeight*16 {
		return
	}
	s.scrollY = dy
	s.sMvStartMin.iMvY = min(s.sMvStartMin.iMvY, dy)
	s.sMvStartMax.iMvY = max(s.sMvStartMax.iMvY, dy)
}

// Keep all spatial predictors and the five-entry search bound. If both
// temporal predictors are present, replace the last one with the scroll.
func (s *SSlice) addScrollCandidate() {
	mv := SMVUnitXY{iMvY: s.scrollY * 4}
	slot := int(s.uiMvcNum)
	for _, existing := range s.sMvc[:slot] {
		if existing == mv {
			return
		}
	}
	if slot == len(s.sMvc) {
		slot--
	} else {
		s.uiMvcNum++
	}
	s.sMvc[slot] = mv
}
