package onnx

import (
	"bufio"
	"context"
	"fmt"
	"image"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/amikos-tech/pure-onnx/ort"
)

const (
	DefaultOCRDetURL  = "https://huggingface.co/SWHL/RapidOCR/resolve/main/PP-OCRv4/ch_PP-OCRv4_det_infer.onnx"
	DefaultOCRRecURL  = "https://huggingface.co/monkt/paddleocr-onnx/resolve/main/languages/latin/rec.onnx"
	DefaultOCRDictURL = "https://huggingface.co/monkt/paddleocr-onnx/resolve/main/languages/latin/dict.txt"

	OCRMaxImageDim = 1600
	ocrDetSize     = 640 // Fixed letterbox canvas for reusable det session (multiple of 32)
	ocrRecHeight   = 48
	ocrRecWidth    = 320
	ocrRecSeqLen   = 40 // 320 / 8 for PP-OCRv4 SVTR_LCNet
)

type OCRAssets struct {
	DetModelPath string
	RecModelPath string
	DictPath     string
}

// EnsureOCRModels downloads PP-OCRv4 detection, Latin/Turkish recognition, and dictionary files.
func EnsureOCRModels(ctx context.Context, baseDir string, logFn func(string)) (*OCRAssets, error) {
	if baseDir == "" {
		baseDir = DefaultModelsDir()
	}
	ocrDir := filepath.Join(baseDir, "pp-ocrv4-latin")
	if err := os.MkdirAll(ocrDir, 0o755); err != nil {
		return nil, fmt.Errorf("create ocr model dir: %w", err)
	}

	detPath := filepath.Join(ocrDir, "det.onnx")
	recPath := filepath.Join(ocrDir, "rec.onnx")
	dictPath := filepath.Join(ocrDir, "dict.txt")

	if err := ensureFile(ctx, detPath, DefaultOCRDetURL, "PP-OCRv4 det.onnx (~4.7 MB)", logFn); err != nil {
		return nil, err
	}
	if err := ensureFile(ctx, recPath, DefaultOCRRecURL, "PP-OCRv4 latin rec.onnx", logFn); err != nil {
		return nil, err
	}
	if err := ensureFile(ctx, dictPath, DefaultOCRDictURL, "PP-OCRv4 latin dict.txt", logFn); err != nil {
		return nil, err
	}

	return &OCRAssets{
		DetModelPath: detPath,
		RecModelPath: recPath,
		DictPath:     dictPath,
	}, nil
}

// OCREngine runs PP-OCRv4 text detection and Latin/Turkish recognition via pure-onnx (zero CGO).
type OCREngine struct {
	mu         sync.Mutex
	dict       []string
	numClasses int
	recHeight  int
	recSeqLen  int

	detSession *ort.AdvancedSession
	detInput   *ort.Tensor[float32]
	detOutput  *ort.Tensor[float32]

	recSession *ort.AdvancedSession
	recInput   *ort.Tensor[float32]
	recOutput  *ort.Tensor[float32]
}

// NewOCREngine initializes the PP-OCRv4 ONNX detection + recognition sessions.
func NewOCREngine(ctx context.Context, modelsDir string, logFn func(string)) (*OCREngine, error) {
	// Ensure ORT runtime is initialized (shares ortInitOnce with Embedder)
	assets, err := EnsureDefaultModel(ctx, modelsDir, logFn)
	if err != nil {
		return nil, err
	}
	ortInitOnce.Do(func() {
		if logFn != nil {
			logFn("ONNX Runtime (purego) baslatiliyor...")
		}
		if assets.ORTLibPath != "" {
			if err := ort.SetSharedLibraryPath(assets.ORTLibPath); err != nil {
				ortInitErr = err
				return
			}
			ortInitErr = ort.InitializeEnvironment()
		} else {
			ortInitErr = ort.InitializeEnvironmentWithBootstrap(
				ort.WithBootstrapCacheDir(assets.ORTCacheDir),
			)
		}
	})
	if ortInitErr != nil {
		return nil, fmt.Errorf("init onnx runtime: %w", ortInitErr)
	}

	ocrAssets, err := EnsureOCRModels(ctx, modelsDir, logFn)
	if err != nil {
		return nil, err
	}

	dict, err := loadOCRDict(ocrAssets.DictPath)
	if err != nil {
		return nil, err
	}

	// Build reusable detection session [1, 3, 640, 640] -> [1, 1, 640, 640]
	detIn, err := ort.NewEmptyTensor[float32](ort.NewShape(1, 3, ocrDetSize, ocrDetSize))
	if err != nil {
		return nil, fmt.Errorf("alloc det input: %w", err)
	}
	detOut, err := ort.NewEmptyTensor[float32](ort.NewShape(1, 1, ocrDetSize, ocrDetSize))
	if err != nil {
		_ = detIn.Destroy()
		return nil, fmt.Errorf("alloc det output: %w", err)
	}

	detSess, err := openSessionAnyOutput(ocrAssets.DetModelPath, "x", []string{"sigmoid_0.tmp_0", "fetch_name_0", "save_infer_model/scale_0.tmp_1"}, detIn, detOut)
	if err != nil {
		_ = detIn.Destroy()
		_ = detOut.Destroy()
		return nil, fmt.Errorf("init det session: %w", err)
	}

	// Build reusable recognition session probing (height=48/32, seqLen=40/80, classes=len+2/len+1)
	var (
		recSess    *ort.AdvancedSession
		recIn      *ort.Tensor[float32]
		recOut     *ort.Tensor[float32]
		numClasses int
		recHeight  int
		recSeqLen  int
	)

	recOutNames := []string{"fetch_name_0", "softmax_11.tmp_0", "softmax_2.tmp_0", "softmax_0.tmp_0", "save_infer_model/scale_0.tmp_1"}
	candidateHeights := []int{48, 32}
	candidateSeqLens := []int{40, 80}
	candidateClasses := []int{len(dict) + 2, len(dict) + 1}
	var lastRecErr error

probeLoop:
	for _, h := range candidateHeights {
		candIn, ierr := ort.NewEmptyTensor[float32](ort.NewShape(1, 3, int64(h), ocrRecWidth))
		if ierr != nil {
			lastRecErr = ierr
			continue
		}
		for _, sl := range candidateSeqLens {
			for _, cls := range candidateClasses {
				candOut, oerr := ort.NewEmptyTensor[float32](ort.NewShape(1, int64(sl), int64(cls)))
				if oerr != nil {
					lastRecErr = oerr
					continue
				}
				sess, serr := openSessionAnyOutput(ocrAssets.RecModelPath, "x", recOutNames, candIn, candOut)
				if serr == nil {
					if rerr := sess.Run(); rerr == nil {
						recSess = sess
						recIn = candIn
						recOut = candOut
						numClasses = cls
						recHeight = h
						recSeqLen = sl
						break probeLoop
					} else {
						lastRecErr = rerr
						_ = sess.Destroy()
						_ = candOut.Destroy()
					}
				} else {
					lastRecErr = serr
					_ = candOut.Destroy()
				}
			}
		}
		_ = candIn.Destroy()
	}

	if recSess == nil {
		_ = detSess.Destroy()
		_ = detIn.Destroy()
		_ = detOut.Destroy()
		return nil, fmt.Errorf("init rec session: %w", lastRecErr)
	}

	return &OCREngine{
		dict:       dict,
		numClasses: numClasses,
		recHeight:  recHeight,
		recSeqLen:  recSeqLen,
		detSession: detSess,
		detInput:   detIn,
		detOutput:  detOut,
		recSession: recSess,
		recInput:   recIn,
		recOutput:  recOut,
	}, nil
}

func openSessionAnyOutput(modelPath, inName string, outNames []string, inVal, outVal ort.Value) (*ort.AdvancedSession, error) {
	var lastErr error
	for _, outName := range outNames {
		sess, err := ort.NewAdvancedSession(modelPath, []string{inName}, []string{outName}, []ort.Value{inVal}, []ort.Value{outVal}, nil)
		if err == nil {
			return sess, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

// Close frees ONNX OCR sessions and tensors.
func (o *OCREngine) Close() error {
	if o == nil {
		return nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.detSession != nil {
		_ = o.detSession.Destroy()
	}
	if o.detInput != nil {
		_ = o.detInput.Destroy()
	}
	if o.detOutput != nil {
		_ = o.detOutput.Destroy()
	}
	if o.recSession != nil {
		_ = o.recSession.Destroy()
	}
	if o.recInput != nil {
		_ = o.recInput.Destroy()
	}
	if o.recOutput != nil {
		_ = o.recOutput.Destroy()
	}
	return nil
}

// RecognizeImage scales the image down to max 1600px (RAM guard), runs PP-OCRv4 text detection,
// and recognizes each detected text line with the Latin/Turkish CTC recognizer.
func (o *OCREngine) RecognizeImage(src image.Image) (string, error) {
	if o == nil {
		return "", fmt.Errorf("ocr engine is nil")
	}

	img := ResizeMaxDim(src, OCRMaxImageDim)

	o.mu.Lock()
	defer o.mu.Unlock()

	boxes, err := o.detectTextBoxes(img)
	if err != nil {
		return "", fmt.Errorf("ocr detect: %w", err)
	}

	// If detector finds no boxes (e.g. single cropped line), fall back to full image recognition
	if len(boxes) == 0 {
		boxes = []image.Rectangle{img.Bounds()}
	}

	var lines []string
	for _, box := range boxes {
		crop := cropImage(img, box)
		txt, err := o.recognizeLine(crop)
		if err != nil {
			continue
		}
		txt = strings.TrimSpace(txt)
		if txt != "" {
			lines = append(lines, txt)
		}
	}

	return strings.Join(lines, "\n"), nil
}

func (o *OCREngine) detectTextBoxes(img image.Image) ([]image.Rectangle, error) {
	b := img.Bounds()
	origW, origH := b.Dx(), b.Dy()
	if origW <= 0 || origH <= 0 {
		return nil, nil
	}

	// Letterbox onto ocrDetSize x ocrDetSize keeping aspect ratio
	scale := math.Min(float64(ocrDetSize)/float64(origW), float64(ocrDetSize)/float64(origH))
	scaledW := int(math.Round(float64(origW) * scale))
	scaledH := int(math.Round(float64(origH) * scale))
	if scaledW < 1 {
		scaledW = 1
	}
	if scaledH < 1 {
		scaledH = 1
	}

	inData := o.detInput.GetData()
	mean := [3]float32{0.485, 0.456, 0.406}
	std := [3]float32{0.229, 0.224, 0.225}
	planeSize := ocrDetSize * ocrDetSize

	// Fill padded background with white normalized
	for c := 0; c < 3; c++ {
		padVal := (1.0 - mean[c]) / std[c]
		off := c * planeSize
		for i := 0; i < planeSize; i++ {
			inData[off+i] = padVal
		}
	}

	for y := 0; y < scaledH; y++ {
		srcY := b.Min.Y + int(float64(y)/scale)
		if srcY >= b.Max.Y {
			srcY = b.Max.Y - 1
		}
		rowOff := y * ocrDetSize
		for x := 0; x < scaledW; x++ {
			srcX := b.Min.X + int(float64(x)/scale)
			if srcX >= b.Max.X {
				srcX = b.Max.X - 1
			}
			r16, g16, b16, _ := img.At(srcX, srcY).RGBA()
			rf := float32(r16>>8) / 255.0
			gf := float32(g16>>8) / 255.0
			bf := float32(b16>>8) / 255.0

			idx := rowOff + x
			inData[idx] = (rf - mean[0]) / std[0]
			inData[planeSize+idx] = (gf - mean[1]) / std[1]
			inData[2*planeSize+idx] = (bf - mean[2]) / std[2]
		}
	}

	if err := o.detSession.Run(); err != nil {
		return nil, err
	}

	probMap := o.detOutput.GetData()
	visited := make([]bool, planeSize)
	const probThresh = float32(0.30)

	var boxes []image.Rectangle
	queue := make([]int, 0, 256)

	for y := 0; y < scaledH; y++ {
		for x := 0; x < scaledW; x++ {
			idx := y*ocrDetSize + x
			if visited[idx] || probMap[idx] < probThresh {
				continue
			}

			// Connected component BFS
			minX, maxX := x, x
			minY, maxY := y, y
			count := 0
			visited[idx] = true
			queue = append(queue[:0], idx)

			for len(queue) > 0 {
				cur := queue[0]
				queue = queue[1:]
				cy, cx := cur/ocrDetSize, cur%ocrDetSize
				count++
				if cx < minX {
					minX = cx
				}
				if cx > maxX {
					maxX = cx
				}
				if cy < minY {
					minY = cy
				}
				if cy > maxY {
					maxY = cy
				}

				// 4-neighbors
				for _, d := range [4][2]int{{-1, 0}, {1, 0}, {0, -1}, {0, 1}} {
					nx, ny := cx+d[0], cy+d[1]
					if nx < 0 || nx >= scaledW || ny < 0 || ny >= scaledH {
						continue
					}
					nidx := ny*ocrDetSize + nx
					if !visited[nidx] && probMap[nidx] >= probThresh {
						visited[nidx] = true
						queue = append(queue, nidx)
					}
				}
			}

			if count < 12 || (maxX-minX) < 6 || (maxY-minY) < 4 {
				continue
			}

			// Unclip/expand box slightly and map back to original image coordinates
			bw := float64(maxX - minX)
			bh := float64(maxY - minY)
			padX := math.Max(4.0, bh*0.45)
			padY := math.Max(3.0, bh*0.35)

			x0 := int(math.Floor((float64(minX) - padX) / scale)) + b.Min.X
			y0 := int(math.Floor((float64(minY) - padY) / scale)) + b.Min.Y
			x1 := int(math.Ceil((float64(maxX) + padX) / scale)) + b.Min.X
			y1 := int(math.Ceil((float64(maxY) + padY) / scale)) + b.Min.Y

			if x0 < b.Min.X {
				x0 = b.Min.X
			}
			if y0 < b.Min.Y {
				y0 = b.Min.Y
			}
			if x1 > b.Max.X {
				x1 = b.Max.X
			}
			if y1 > b.Max.Y {
				y1 = b.Max.Y
			}
			if bw > 0 && x1 > x0 && y1 > y0 {
				boxes = append(boxes, image.Rect(x0, y0, x1, y1))
			}
		}
	}

	// Sort reading order: top-to-bottom (grouping same line within 12px), then left-to-right
	sort.Slice(boxes, func(i, j int) bool {
		dy := boxes[i].Min.Y - boxes[j].Min.Y
		if dy < -12 {
			return true
		}
		if dy > 12 {
			return false
		}
		return boxes[i].Min.X < boxes[j].Min.X
	})

	return boxes, nil
}

func (o *OCREngine) recognizeLine(crop image.Image) (string, error) {
	b := crop.Bounds()
	cw, ch := b.Dx(), b.Dy()
	if cw <= 0 || ch <= 0 {
		return "", nil
	}

	ratio := float64(cw) / float64(ch)
	targetW := int(math.Ceil(float64(o.recHeight) * ratio))
	if targetW > ocrRecWidth {
		targetW = ocrRecWidth
	}
	if targetW < 1 {
		targetW = 1
	}

	inData := o.recInput.GetData()
	for i := range inData {
		inData[i] = 0 // 0.0 after (x-0.5)/0.5 normalization
	}

	planeSize := o.recHeight * ocrRecWidth
	for y := 0; y < o.recHeight; y++ {
		srcY := b.Min.Y + int(float64(y)*float64(ch)/float64(o.recHeight))
		if srcY >= b.Max.Y {
			srcY = b.Max.Y - 1
		}
		rowOff := y * ocrRecWidth
		for x := 0; x < targetW; x++ {
			srcX := b.Min.X + int(float64(x)*float64(cw)/float64(targetW))
			if srcX >= b.Max.X {
				srcX = b.Max.X - 1
			}
			r16, g16, b16, _ := crop.At(srcX, srcY).RGBA()
			// PaddleOCR rec expects BGR normalized to [-1, 1]
			rf := (float32(r16>>8)/255.0 - 0.5) / 0.5
			gf := (float32(g16>>8)/255.0 - 0.5) / 0.5
			bf := (float32(b16>>8)/255.0 - 0.5) / 0.5

			idx := rowOff + x
			inData[idx] = bf
			inData[planeSize+idx] = gf
			inData[2*planeSize+idx] = rf
		}
	}

	if err := o.recSession.Run(); err != nil {
		return "", err
	}

	// CTC greedy decode
	logits := o.recOutput.GetData()
	var sb strings.Builder
	prevIdx := -1

	for t := 0; t < o.recSeqLen; t++ {
		off := t * o.numClasses
		bestIdx := 0
		bestVal := logits[off]
		for c := 1; c < o.numClasses; c++ {
			if logits[off+c] > bestVal {
				bestVal = logits[off+c]
				bestIdx = c
			}
		}

		if bestIdx != 0 && bestIdx != prevIdx {
			dictIdx := bestIdx - 1
			if dictIdx >= 0 && dictIdx < len(o.dict) {
				sb.WriteString(o.dict[dictIdx])
			} else if dictIdx == len(o.dict) {
				sb.WriteByte(' ')
			}
		}
		prevIdx = bestIdx
	}

	return sb.String(), nil
}

// ResizeMaxDim scales an image down proportionally if its longest side exceeds maxDim.
func ResizeMaxDim(src image.Image, maxDim int) image.Image {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if maxDim <= 0 || (w <= maxDim && h <= maxDim) {
		return src
	}

	scale := float64(maxDim) / float64(max(w, h))
	nw := int(math.Round(float64(w) * scale))
	nh := int(math.Round(float64(h) * scale))
	if nw < 1 {
		nw = 1
	}
	if nh < 1 {
		nh = 1
	}

	dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
	for y := 0; y < nh; y++ {
		sy := b.Min.Y + int(float64(y)/scale)
		if sy >= b.Max.Y {
			sy = b.Max.Y - 1
		}
		for x := 0; x < nw; x++ {
			sx := b.Min.X + int(float64(x)/scale)
			if sx >= b.Max.X {
				sx = b.Max.X - 1
			}
			dst.Set(x, y, src.At(sx, sy))
		}
	}
	return dst
}

func cropImage(src image.Image, rect image.Rectangle) image.Image {
	type subImager interface {
		SubImage(r image.Rectangle) image.Image
	}
	if si, ok := src.(subImager); ok {
		return si.SubImage(rect)
	}
	dst := image.NewRGBA(image.Rect(0, 0, rect.Dx(), rect.Dy()))
	for y := rect.Min.Y; y < rect.Max.Y; y++ {
		for x := rect.Min.X; x < rect.Max.X; x++ {
			dst.Set(x-rect.Min.X, y-rect.Min.Y, src.At(x, y))
		}
	}
	return dst
}

func loadOCRDict(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open ocr dict: %w", err)
	}
	defer f.Close()

	var dict []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		dict = append(dict, sc.Text())
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return dict, nil
}
