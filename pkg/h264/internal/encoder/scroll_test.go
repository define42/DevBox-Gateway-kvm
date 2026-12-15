package encoder

import (
	"bytes"
	"math/rand/v2"
	"testing"

	"github.com/define42/DevBox-Gateway-kvm/pkg/h264/api"
)

func scrollTexture(stride, height int) []byte {
	rng := rand.New(rand.NewPCG(123, 456))
	plane := make([]byte, stride*height)
	for i := range plane {
		plane[i] = byte(rng.Uint32())
	}
	return plane
}

// Move one pane, leaving the stationary desktop and newly exposed rows intact.
func scrollPane(dst, src []byte, stride, x0, x1, dy int) {
	height := len(src) / stride
	for y := max(0, -dy); y < min(height, height-dy); y++ {
		copy(dst[y*stride+x0:y*stride+x1], src[(y+dy)*stride+x0:(y+dy)*stride+x1])
	}
}

func TestScrollDetection(t *testing.T) {
	t.Parallel()
	const width, height, stride = 640, 768, 672
	prev := scrollTexture(stride, height)
	for _, test := range []struct{ dy, want int }{
		{0, 0}, {8, 0}, {-47, 0}, {48, 48}, {-48, -48}, {129, 129},
		{-319, -319}, {320, 320}, {-320, -320}, {321, 0},
	} {
		cur := bytes.Clone(prev)
		scrollPane(cur, prev, stride, width/4, width*3/4, test.dy)
		if got := detectScroll(cur, prev, width, height, stride, maxScrollPixels, false); int(got) != test.want {
			t.Errorf("shift %d: detected %d, want %d", test.dy, got, test.want)
		}
	}
	cur := bytes.Clone(prev)
	scrollPane(cur, prev, stride, 0, width/2, 96)
	scrollPane(cur, prev, stride, width/2, width, -96)
	if got := detectScroll(cur, prev, width, height, stride, maxScrollPixels, false); got != 0 {
		t.Errorf("equally strong opposing shifts yielded %d", got)
	}
	for y := 32; y < height; y++ {
		copy(prev[y*stride:], prev[(y%32)*stride:(y%32+1)*stride])
	}
	scrollPane(cur, prev, stride, 0, width, 97)
	if got := detectScroll(cur, prev, width, height, stride, maxScrollPixels, false); got != 0 {
		t.Errorf("repeating rows yielded %d", got)
	}
}

func TestScrollInvalidGeometry(t *testing.T) {
	t.Parallel()
	const width, height = 640, 512
	prev := scrollTexture(width, height)
	cur := bytes.Clone(prev)
	scrollPane(cur, prev, width, 0, width, 96)
	for _, test := range []struct {
		w, h, stride      int
		current, previous []byte
	}{
		{width, height, width, cur[:len(cur)-1], prev},
		{width, height, width, cur, prev[:len(prev)-1]},
		{width, height, 0, cur, prev},
		{128, height, width, cur, prev},
		{width, 128, width, cur, prev},
		{width, 4097, width, cur, prev},
	} {
		if got := detectScroll(test.current, test.previous, test.w, test.h, test.stride, maxScrollPixels, false); got != 0 {
			t.Errorf("invalid %dx%d stride %d yielded %d", test.w, test.h, test.stride, got)
		}
	}
}

func TestScrollLimitsAndCosts(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		level api.ELevelIdc
		want  int
	}{
		{api.LEVEL_UNKNOWN, 0}, {api.LEVEL_1_0, 62}, {api.LEVEL_1_1, 126},
		{api.LEVEL_2_1, 254}, {api.LEVEL_3_1, 320}, {api.LEVEL_5_2, 320},
	} {
		if got := scrollLimit(test.level); got != test.want {
			t.Errorf("level %v: got limit %d, want %d", test.level, got, test.want)
		}
	}

	const width, height = 640, 768
	const blocks = (width / 16) * (height / 16)
	prev := scrollTexture(width, height)
	cur := bytes.Clone(prev)
	scrollPane(cur, prev, width, width/4, width*3/4, -320)
	ctx := &sWelsEncCtx{pSvcParam: unchangedTestParams()}
	s := &ctx.unchanged
	s.width, s.height = width, height
	s.macroblocks = make([]bool, blocks)
	s.changed = blocks / 2
	ctx.pSvcParam.SSpatialLayers[0].UiLevelIdc = api.LEVEL_2_1
	ctx.prepareScroll(cur, prev, width)
	if s.scrollY != 0 || ctx.pMvdCostTable != nil {
		t.Fatal("enabled a scroll outside the level's motion range")
	}
	ctx.pSvcParam.SSpatialLayers[0].UiLevelIdc = api.LEVEL_5_2
	ctx.prepareScroll(cur, prev, width)
	if s.scrollY != -320 {
		t.Fatalf("got shift %d", s.scrollY)
	}
	// The predictor and the chosen vector may have opposite signs at the
	// search extremes. Check both ends of the first and last QP rows.
	const delta = 2 * (320*4 + 7)
	for _, qp := range []int32{0, 51} {
		for _, d := range []int32{-delta, 0, delta} {
			i := qp*ctx.iMvdCostTableStride + ctx.iMvdCostTableSize + d
			want := uint16(uint32(g_kiQpCostTable[qp]) * BsSizeSE(d))
			if got := ctx.pMvdCostTable[i]; got != want {
				t.Errorf("QP %d delta %d: cost %d, want %d", qp, d, got, want)
			}
		}
	}
	table := &ctx.pMvdCostTable[0]
	ctx.prepareScroll(prev, cur, width)
	if s.scrollY != 320 || table != &ctx.pMvdCostTable[0] {
		t.Fatal("reverse scroll failed to reuse motion costs")
	}
	s.changed = blocks
	scrollPane(cur, prev, width, 0, width, 128)
	ctx.prepareScroll(cur, prev, width)
	if s.scrollY != 128 {
		t.Errorf("full-screen scroll yielded %d", s.scrollY)
	}
	ctx.prepareScroll(bytes.Repeat([]byte{80}, len(cur)), prev, width)
	if s.scrollY != 0 {
		t.Errorf("flat scene cut yielded %d", s.scrollY)
	}
	for _, changed := range []int{0, blocks/32 - 1} {
		s.changed = changed
		ctx.prepareScroll(cur, prev, width)
		if s.scrollY != 0 {
			t.Errorf("enabled scroll with %d/%d changed blocks", s.changed, blocks)
		}
	}
}

func TestScrollCandidateBounds(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		dy              int16
		row             int32
		want, low, high int16
	}{
		{96, 9, 96, -32, 96}, {96, 10, 0, -32, 32},
		{-96, 6, -96, -96, 32}, {-96, 5, 0, -32, 32},
	} {
		s := SSlice{sMvStartMin: SMVUnitXY{-16, -32}, sMvStartMax: SMVUnitXY{16, 32}}
		s.setScrollCandidate(test.dy, test.row, 16)
		if s.scrollY != test.want || s.sMvStartMin != (SMVUnitXY{-16, test.low}) ||
			s.sMvStartMax != (SMVUnitXY{16, test.high}) {
			t.Errorf("row %d shift %d: candidate %d, bounds %v..%v",
				test.row, test.dy, s.scrollY, s.sMvStartMin, s.sMvStartMax)
		}
	}
	full := SSlice{scrollY: 96, uiMvcNum: 5}
	full.sMvc[1] = SMVUnitXY{iMvY: 96 * 4}
	full.sMvc[4] = SMVUnitXY{iMvX: 4}
	before := full.sMvc
	full.addScrollCandidate()
	if full.sMvc != before {
		t.Fatal("duplicate scroll displaced a temporal predictor")
	}
	for _, count := range []uint8{2, 5} {
		s := SSlice{scrollY: -129, uiMvcNum: count}
		s.sMvc[1] = SMVUnitXY{1, 2}
		s.addScrollCandidate()
		n := min(count+1, 5)
		if s.uiMvcNum != n || s.sMvc[n-1] != (SMVUnitXY{iMvY: -516}) || s.sMvc[1] != (SMVUnitXY{1, 2}) {
			t.Errorf("started with %d predictors, got count=%d candidates=%v", count, s.uiMvcNum, s.sMvc)
		}
	}
}

func TestScrollMotionInEncoder(t *testing.T) {
	t.Parallel()
	const width, height = 640, 512
	codec := NewCWelsH264SVCEncoder()
	defer codec.Uninitialize()
	param := unchangedTestParams().SEncParamExt
	param.IPicWidth, param.IPicHeight, param.FMaxFrameRate = width, height, 60
	layer := &param.SSpatialLayers[0]
	layer.IVideoWidth, layer.IVideoHeight, layer.FFrameRate = width, height, 60
	layer.SSliceArgument.UiSliceNum = 1
	param.BUseLoadBalancing, param.BEnableSceneChangeDetect, param.BEnableFrameSkip = false, false, false
	if code := codec.InitializeExt(&param); code != 0 {
		t.Fatalf("initialize: %d", code)
	}
	before := scrollTexture(width, height)
	// Give the page texture without forcing the IDR to code pixel noise.
	for y := range height {
		for x := range width {
			before[y*width+x] = before[y*width+x/8*8]
		}
	}
	after := bytes.Clone(before)
	scrollPane(after, before, width, width/4, width*3/4, 129)
	mask := make([]bool, (width/16)*(height/16))
	for i := range mask {
		x := (i % (width / 16)) * 16
		mask[i] = x < width/4 || x >= width*3/4
	}
	source := &api.SSourcePicture{
		IColorFormat: int32(api.VideoFormatI420), IPicWidth: width, IPicHeight: height,
		IStride: [4]int32{width, width / 2, width / 2},
	}
	source.PData[1] = bytes.Repeat([]byte{128}, width*height/4)
	source.PData[2] = bytes.Clone(source.PData[1])
	for i, frame := range []struct {
		y     []byte
		hints []bool
		want  int16
	}{
		{before, nil, 0}, {after, mask, 129}, {before, mask, -129},
		{after, nil, 0}, {before, mask[:1], 0},
	} {
		source.UiTimeStamp = int64(i * 16)
		source.PData[0], source.UnchangedMacroblocks = frame.y, frame.hints
		var output api.SFrameBSInfo
		if code := codec.EncodeFrame(source, &output); code != 0 {
			t.Fatalf("frame %d encode: %d", i, code)
		}
		ctx := codec.m_pEncContext
		if ctx.unchanged.scrollY != 0 {
			t.Fatal("retained scroll across frames")
		}
		var matches int
		for _, mv := range ctx.pCurDqLayer.pDecPic.sMvList {
			if mv.iMvX == 0 && (mv.iMvY == 129*4 || mv.iMvY == -129*4) {
				if mv.iMvY != 4*frame.want {
					t.Fatalf("frame %d: unexpected vector %v", i, mv)
				}
				matches++
			}
		}
		if frame.want != 0 && matches == 0 {
			t.Errorf("frame %d: no macroblock used the %d-pixel shift", i, frame.want)
		}
	}
}

func BenchmarkScrollDetection4K(b *testing.B) {
	const width, height = 3840, 2160
	prev := scrollTexture(width, height)
	for _, shift := range []struct {
		name string
		dy   int
	}{{"Small", 8}, {"Large", 128}} {
		b.Run(shift.name, func(b *testing.B) {
			cur := bytes.Clone(prev)
			scrollPane(cur, prev, width, 1408, 2432, shift.dy)
			b.ReportAllocs()
			for b.Loop() {
				detectScroll(cur, prev, width, height, width, maxScrollPixels, false)
			}
		})
	}
}
