package tui

import (
	"bytes"
	"container/list"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/fnv"
	"image"
	"image/color"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"math"
	"os"
	"strconv"
	"strings"
)

const (
	singleThumbMaxW = 24
	singleThumbH    = 8

	albumCellThumbW = 18
	albumCellThumbH = 7
	albumCellOuterW = albumCellThumbW + 2 // 1 col left border/pad + 18 cols + 1 col right border/pad

	maxKittySourceDim = 384
	kittyChunkSize    = 4096
)

// ImageProtocol selects the terminal inline-image rendering protocol.
// Detection order matches Concord (Kitty -> iTerm2 -> halfblocks; Sixel is
// omitted because pure-Go encoding without new dependencies would require a
// full color-quantization + RLE sixel encoder).
type ImageProtocol uint8

const (
	ProtoHalfblocks ImageProtocol = iota
	ProtoKitty
	ProtoIterm2
)

func (p ImageProtocol) String() string {
	switch p {
	case ProtoKitty:
		return "kitty"
	case ProtoIterm2:
		return "iterm2"
	default:
		return "halfblocks"
	}
}

// ImageQuality controls downsampling targets for Kitty/iTerm2 inline images.
type ImageQuality uint8

const (
	QualityBalanced ImageQuality = iota
	QualityEfficient
	QualityHigh
	QualityOriginal
)

func (q ImageQuality) String() string {
	switch q {
	case QualityEfficient:
		return "efficient"
	case QualityHigh:
		return "high"
	case QualityOriginal:
		return "original"
	default:
		return "balanced"
	}
}

func (q ImageQuality) thumbMaxDim() int {
	switch q {
	case QualityEfficient:
		return 192
	case QualityHigh:
		return 768
	case QualityOriginal:
		return 0
	default:
		return maxKittySourceDim
	}
}

func (q ImageQuality) viewerMaxDim() int {
	switch q {
	case QualityEfficient:
		return 384
	case QualityHigh:
		return 1200
	case QualityOriginal:
		return 0
	default:
		return 768
	}
}

type thumbStatus uint8

const (
	thumbMissing thumbStatus = iota
	thumbLoading
	thumbReady
	thumbFailed
)

type thumbEntry struct {
	key          string // chatID + "\x00" + msgID
	lruElem      *list.Element
	status       thumbStatus
	single       thumbBlock
	album        thumbBlock
	srcW, srcH   int
	viewerStatus thumbStatus
	viewerProto  ImageProtocol
	viewerMaxW   int
	viewerMaxH   int
	viewer       thumbBlock
}

type thumbBlock struct {
	Rows     []string // pre-rendered lines for half-block (len <= Height)
	Width    int
	Height   int
	Protocol ImageProtocol
	ImageID  uint32
	Transmit string
}

type inlinePlacement struct {
	Protocol ImageProtocol
	ImageID  uint32
	X        int
	Y        int
	Width    int
	Height   int
	Text     string
}

func (p inlinePlacement) rect() image.Rectangle {
	return image.Rect(p.X, p.Y, p.X+p.Width, p.Y+p.Height)
}

func detectImageProtocolFromEnv() ImageProtocol {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("LINE_TUI_IMAGE_PROTOCOL"))) {
	case "kitty":
		return ProtoKitty
	case "iterm2", "iterm":
		return ProtoIterm2
	case "halfblocks", "halfblock", "sixel":
		return ProtoHalfblocks
	}
	if os.Getenv("WT_SESSION") != "" || strings.EqualFold(strings.TrimSpace(os.Getenv("TERM")), "dumb") {
		return ProtoHalfblocks
	}
	if os.Getenv("KITTY_WINDOW_ID") != "" || os.Getenv("GHOSTTY_RESOURCES_DIR") != "" {
		return ProtoKitty
	}
	term := strings.ToLower(os.Getenv("TERM"))
	if strings.Contains(term, "kitty") {
		return ProtoKitty
	}
	prog := os.Getenv("TERM_PROGRAM")
	progLower := strings.ToLower(prog)
	if progLower == "wezterm" || progLower == "ghostty" {
		return ProtoKitty
	}
	lcTerm := os.Getenv("LC_TERMINAL")
	if strings.Contains(prog, "iTerm") || strings.Contains(lcTerm, "iTerm") {
		return ProtoIterm2
	}
	return ProtoHalfblocks
}

func detectImageQualityFromEnv() ImageQuality {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("LINE_TUI_IMAGE_QUALITY"))) {
	case "efficient":
		return QualityEfficient
	case "high":
		return QualityHigh
	case "original":
		return QualityOriginal
	default:
		return QualityBalanced
	}
}

// decodeAndRenderThumbnails decodes raw image bytes once off the UI thread and
// pre-renders both single-image and album-cell variants so View() never decodes
// or resizes images.
func decodeAndRenderThumbnails(data []byte, proto ImageProtocol, quality ImageQuality, singleID, albumID uint32) (single, album thumbBlock, srcW, srcH int, err error) {
	if len(data) == 0 {
		return thumbBlock{}, thumbBlock{}, 0, 0, errors.New("empty image data")
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return thumbBlock{}, thumbBlock{}, 0, 0, err
	}
	b := src.Bounds()
	srcW, srcH = b.Dx(), b.Dy()
	if srcW <= 0 || srcH <= 0 {
		return thumbBlock{}, thumbBlock{}, 0, 0, errors.New("empty image bounds")
	}

	if proto == ProtoKitty || proto == ProtoIterm2 {
		scaled := downsampleForProtocol(src, quality.thumbMaxDim())
		var pngBuf bytes.Buffer
		if err := png.Encode(&pngBuf, scaled); err != nil {
			return thumbBlock{}, thumbBlock{}, 0, 0, err
		}
		sb := scaled.Bounds()
		sw, sh := fitThumbCells(srcW, srcH, singleThumbMaxW, singleThumbH)
		aw, ah := fitThumbCells(srcW, srcH, albumCellThumbW, albumCellThumbH)

		if proto == ProtoIterm2 {
			rawPNG := pngBuf.Bytes()
			single = thumbBlock{
				Width:    sw,
				Height:   sh,
				Protocol: ProtoIterm2,
				Transmit: buildIterm2Transmit(sw, sh, rawPNG),
			}
			album = thumbBlock{
				Width:    aw,
				Height:   ah,
				Protocol: ProtoIterm2,
				Transmit: buildIterm2Transmit(aw, ah, rawPNG),
			}
			return single, album, srcW, srcH, nil
		}

		b64 := base64.StdEncoding.EncodeToString(pngBuf.Bytes())
		single = thumbBlock{
			Width:    sw,
			Height:   sh,
			Protocol: ProtoKitty,
			ImageID:  singleID,
			Transmit: buildKittyTransmit(singleID, sb.Dx(), sb.Dy(), sw, sh, b64),
		}
		album = thumbBlock{
			Width:    aw,
			Height:   ah,
			Protocol: ProtoKitty,
			ImageID:  albumID,
			Transmit: buildKittyTransmit(albumID, sb.Dx(), sb.Dy(), aw, ah, b64),
		}
		return single, album, srcW, srcH, nil
	}

	single = renderHalfBlockThumb(src, singleThumbMaxW, singleThumbH)
	album = renderHalfBlockThumb(src, albumCellThumbW, albumCellThumbH)
	return single, album, srcW, srcH, nil
}

// decodeAndRenderViewerImage decodes raw image bytes for the large centered
// image viewer at the given max cell bounds.
func decodeAndRenderViewerImage(data []byte, proto ImageProtocol, quality ImageQuality, maxW, maxH int, imageID uint32) (thumbBlock, int, int, error) {
	return decodeAndRenderBlock(data, proto, quality.viewerMaxDim(), maxW, maxH, imageID)
}

// decodeAndRenderStickerTile decodes raw sticker image bytes for a sticker
// picker grid tile at the given max cell bounds.
func decodeAndRenderStickerTile(data []byte, proto ImageProtocol, quality ImageQuality, maxW, maxH int, imageID uint32) (thumbBlock, error) {
	block, _, _, err := decodeAndRenderBlock(data, proto, quality.thumbMaxDim(), maxW, maxH, imageID)
	return block, err
}

func decodeAndRenderBlock(data []byte, proto ImageProtocol, maxDim, maxW, maxH int, imageID uint32) (thumbBlock, int, int, error) {
	if len(data) == 0 {
		return thumbBlock{}, 0, 0, errors.New("empty image data")
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return thumbBlock{}, 0, 0, err
	}
	b := src.Bounds()
	srcW, srcH := b.Dx(), b.Dy()
	if srcW <= 0 || srcH <= 0 {
		return thumbBlock{}, 0, 0, errors.New("empty image bounds")
	}
	if proto == ProtoKitty || proto == ProtoIterm2 {
		scaled := downsampleForProtocol(src, maxDim)
		var pngBuf bytes.Buffer
		if err := png.Encode(&pngBuf, scaled); err != nil {
			return thumbBlock{}, 0, 0, err
		}
		vw, vh := fitThumbCells(srcW, srcH, maxW, maxH)
		if proto == ProtoIterm2 {
			return thumbBlock{
				Width:    vw,
				Height:   vh,
				Protocol: ProtoIterm2,
				Transmit: buildIterm2Transmit(vw, vh, pngBuf.Bytes()),
			}, srcW, srcH, nil
		}
		sb := scaled.Bounds()
		b64 := base64.StdEncoding.EncodeToString(pngBuf.Bytes())
		return thumbBlock{
			Width:    vw,
			Height:   vh,
			Protocol: ProtoKitty,
			ImageID:  imageID,
			Transmit: buildKittyTransmit(imageID, sb.Dx(), sb.Dy(), vw, vh, b64),
		}, srcW, srcH, nil
	}
	return renderHalfBlockThumb(src, maxW, maxH), srcW, srcH, nil
}

// fitThumbCells computes aspect-preserving cell dimensions within maxW x maxH,
// assuming terminal cells are approximately 1:2 (width:height) in pixels.
func fitThumbCells(srcW, srcH, maxW, maxH int) (int, int) {
	if srcW <= 0 || srcH <= 0 || maxW <= 0 || maxH <= 0 {
		return max(1, maxW), max(1, maxH)
	}
	availPxW := float64(maxW)
	availPxH := float64(maxH * 2)
	scale := math.Min(availPxW/float64(srcW), availPxH/float64(srcH))
	w := int(math.Round(float64(srcW) * scale))
	h := int(math.Round(float64(srcH) * scale / 2.0))
	if w < 1 {
		w = 1
	}
	if w > maxW {
		w = maxW
	}
	if h < 1 {
		h = 1
	}
	if h > maxH {
		h = maxH
	}
	return w, h
}

// compositeOverPanel composites an alpha-premultiplied RGBA pixel over panelColor (#1e1f29).
func compositeOverPanel(c color.RGBA) color.RGBA {
	if c.A == 255 {
		return c
	}
	const bgR, bgG, bgB = 0x1e, 0x1f, 0x29
	inv := uint16(255 - c.A)
	return color.RGBA{
		R: uint8(min(255, uint16(c.R)+(bgR*inv)/255)),
		G: uint8(min(255, uint16(c.G)+(bgG*inv)/255)),
		B: uint8(min(255, uint16(c.B)+(bgB*inv)/255)),
		A: 255,
	}
}

func renderHalfBlockExact(src image.Image, w, h int) []string {
	if w <= 0 || h <= 0 {
		return nil
	}
	px := boxSampleImage(src, w, h*2)
	rows := make([]string, h)
	var line strings.Builder
	line.Grow(w * 24)
	for row := 0; row < h; row++ {
		line.Reset()
		yTop := row * 2
		yBot := yTop + 1
		for col := 0; col < w; col++ {
			top := compositeOverPanel(px.RGBAAt(col, yTop))
			bot := compositeOverPanel(px.RGBAAt(col, yBot))
			fmt.Fprintf(&line, "\x1b[38;2;%d;%d;%d;48;2;%d;%d;%dm▀",
				top.R, top.G, top.B, bot.R, bot.G, bot.B)
		}
		line.WriteString("\x1b[0m")
		rows[row] = line.String()
	}
	return rows
}

func renderHalfBlockThumb(src image.Image, maxW, maxH int) thumbBlock {
	b := src.Bounds()
	w, h := fitThumbCells(b.Dx(), b.Dy(), maxW, maxH)
	return thumbBlock{
		Rows:   renderHalfBlockExact(src, w, h),
		Width:  w,
		Height: h,
	}
}

// decodeAndRenderAvatar decodes a chat/user avatar image into fixed-size
// halfblock rows for the chat list (6x3), inline messages (4x2), and details pane (10x4).
func decodeAndRenderAvatar(data []byte) (listRows, msgRows, detailsRows []string, err error) {
	if len(data) == 0 {
		return nil, nil, nil, errors.New("empty avatar data")
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, nil, nil, err
	}
	return renderHalfBlockExact(src, 6, 3), renderHalfBlockExact(src, 4, 2), renderHalfBlockExact(src, 10, 4), nil
}

func downsampleForProtocol(src image.Image, maxDim int) image.Image {
	if maxDim <= 0 {
		return src
	}
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw <= maxDim && sh <= maxDim {
		return src
	}
	scale := float64(maxDim) / float64(max(sw, sh))
	dw := max(1, int(math.Round(float64(sw)*scale)))
	dh := max(1, int(math.Round(float64(sh)*scale)))
	return boxSampleImage(src, dw, dh)
}

func buildIterm2Transmit(cellsW, cellsH int, pngBytes []byte) string {
	b64 := base64.StdEncoding.EncodeToString(pngBytes)
	return fmt.Sprintf("\x1b]1337;File=inline=1;width=%d;height=%d;preserveAspectRatio=1;size=%d:%s\x07",
		cellsW, cellsH, len(pngBytes), b64)
}

func boxSampleImage(src image.Image, dstW, dstH int) *image.RGBA {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	for dy := 0; dy < dstH; dy++ {
		sy0 := b.Min.Y + (dy*sh)/dstH
		sy1 := b.Min.Y + ((dy+1)*sh)/dstH
		if sy1 <= sy0 {
			sy1 = sy0 + 1
		}
		if sy1 > b.Max.Y {
			sy1 = b.Max.Y
		}
		for dx := 0; dx < dstW; dx++ {
			sx0 := b.Min.X + (dx*sw)/dstW
			sx1 := b.Min.X + ((dx+1)*sw)/dstW
			if sx1 <= sx0 {
				sx1 = sx0 + 1
			}
			if sx1 > b.Max.X {
				sx1 = b.Max.X
			}
			var sr, sg, sb, sa uint64
			var count uint64
			for sy := sy0; sy < sy1; sy++ {
				for sx := sx0; sx < sx1; sx++ {
					r, g, bl, a := src.At(sx, sy).RGBA()
					sr += uint64(r >> 8)
					sg += uint64(g >> 8)
					sb += uint64(bl >> 8)
					sa += uint64(a >> 8)
					count++
				}
			}
			if count == 0 {
				count = 1
			}
			dst.SetRGBA(dx, dy, color.RGBA{
				R: uint8(sr / count),
				G: uint8(sg / count),
				B: uint8(sb / count),
				A: uint8(sa / count),
			})
		}
	}
	return dst
}

func buildKittyTransmit(imageID uint32, srcW, srcH, cellsW, cellsH int, b64Payload string) string {
	var b strings.Builder
	b.Grow(len(b64Payload) + 128)
	for offset := 0; offset < len(b64Payload); offset += kittyChunkSize {
		end := min(offset+kittyChunkSize, len(b64Payload))
		more := 0
		if end < len(b64Payload) {
			more = 1
		}
		b.WriteString("\x1b_G")
		if offset == 0 {
			fmt.Fprintf(&b, "a=T,f=100,i=%d,p=1,s=%d,v=%d,c=%d,r=%d,q=2,m=%d",
				imageID, srcW, srcH, cellsW, cellsH, more)
		} else {
			fmt.Fprintf(&b, "m=%d", more)
		}
		b.WriteByte(';')
		b.WriteString(b64Payload[offset:end])
		b.WriteString("\x1b\\")
	}
	return b.String()
}

// clipInlinePlacementsWithOverlay clips Kitty placements to clipRect and
// subtracts any opaque overlay rectangles (e.g. modals, toasts).
func clipInlinePlacementsWithOverlay(placements []inlinePlacement, clipRect image.Rectangle, overlays ...image.Rectangle) []inlinePlacement {
	if len(placements) == 0 || clipRect.Empty() {
		return nil
	}
	out := make([]inlinePlacement, 0, len(placements))
	for _, p := range placements {
		box := p.rect()
		visible := box.Intersect(clipRect)
		if visible.Empty() {
			continue
		}
		regions := []image.Rectangle{visible}
		for _, ov := range overlays {
			if ov.Empty() {
				continue
			}
			var next []image.Rectangle
			for _, r := range regions {
				next = append(next, subtractRect(r, ov)...)
			}
			regions = next
		}
		for idx, region := range regions {
			if region == box {
				out = append(out, p)
				continue
			}
			if p.Protocol == ProtoKitty {
				if cropped, ok := cropInlinePlacement(p, region, derivedInlineID(p.ImageID, idx)); ok {
					out = append(out, cropped)
				}
			}
		}
	}
	return out
}

func cropInlinePlacement(p inlinePlacement, visible image.Rectangle, imageID uint32) (inlinePlacement, bool) {
	if visible == p.rect() {
		return p, true
	}
	s, v, ok := parseKittySourceDims(p.Text)
	if !ok || p.Width <= 0 || p.Height <= 0 {
		return inlinePlacement{}, false
	}
	curX, curY, curW, curH := parseKittySourceRect(p.Text, s, v)
	lx := visible.Min.X - p.X
	ly := visible.Min.Y - p.Y
	lw := visible.Dx()
	lh := visible.Dy()

	srcX := curX + int(float64(lx)*float64(curW)/float64(p.Width)+0.5)
	srcY := curY + int(float64(ly)*float64(curH)/float64(p.Height)+0.5)
	srcW := int(float64(lw)*float64(curW)/float64(p.Width) + 0.5)
	srcH := int(float64(lh)*float64(curH)/float64(p.Height) + 0.5)
	srcW = min(s-srcX, min(curW, max(1, srcW)))
	srcH = min(v-srcY, min(curH, max(1, srcH)))
	if srcX+srcW > curX+curW {
		srcW = curX + curW - srcX
	}
	if srcY+srcH > curY+curH {
		srcH = curY + curH - srcY
	}
	if srcW <= 0 || srcH <= 0 {
		return inlinePlacement{}, false
	}
	text, err := rewriteKittyTransmit(p.Text, imageID, lw, lh, srcX, srcY, srcW, srcH)
	if err != nil {
		return inlinePlacement{}, false
	}
	return inlinePlacement{
		Protocol: p.Protocol,
		ImageID:  imageID,
		X:        visible.Min.X,
		Y:        visible.Min.Y,
		Width:    lw,
		Height:   lh,
		Text:     text,
	}, true
}

func subtractRect(base, cover image.Rectangle) []image.Rectangle {
	if base.Empty() || cover.Empty() || !base.Overlaps(cover) {
		return []image.Rectangle{base}
	}
	var result []image.Rectangle
	if cover.Min.Y > base.Min.Y {
		result = append(result, image.Rect(base.Min.X, base.Min.Y, base.Max.X, min(base.Max.Y, cover.Min.Y)))
	}
	midMinY := max(base.Min.Y, cover.Min.Y)
	midMaxY := min(base.Max.Y, cover.Max.Y)
	if midMinY < midMaxY {
		if cover.Min.X > base.Min.X {
			result = append(result, image.Rect(base.Min.X, midMinY, min(base.Max.X, cover.Min.X), midMaxY))
		}
		if cover.Max.X < base.Max.X {
			result = append(result, image.Rect(max(base.Min.X, cover.Max.X), midMinY, base.Max.X, midMaxY))
		}
	}
	if cover.Max.Y < base.Max.Y {
		result = append(result, image.Rect(base.Min.X, max(base.Min.Y, cover.Max.Y), base.Max.X, base.Max.Y))
	}
	return result
}

func derivedInlineID(base uint32, sub int) uint32 {
	h := fnv.New32a()
	var buf [8]byte
	binary.LittleEndian.PutUint32(buf[:4], base)
	binary.LittleEndian.PutUint32(buf[4:], uint32(sub))
	h.Write(buf[:])
	id := h.Sum32()
	if id == 0 {
		return 1
	}
	return id
}

func firstKittyControl(transmit string) (string, bool) {
	idx := strings.Index(transmit, "\x1b_G")
	if idx < 0 {
		return "", false
	}
	semi := strings.IndexByte(transmit[idx:], ';')
	if semi < 0 {
		return "", false
	}
	return transmit[idx+3 : idx+semi], true
}

func parseKittySourceDims(transmit string) (width, height int, ok bool) {
	control, ok := firstKittyControl(transmit)
	if !ok {
		return 0, 0, false
	}
	for _, token := range strings.Split(control, ",") {
		key, val, cut := strings.Cut(token, "=")
		if !cut {
			continue
		}
		switch key {
		case "s":
			width, _ = strconv.Atoi(val)
		case "v":
			height, _ = strconv.Atoi(val)
		}
	}
	return width, height, width > 0 && height > 0
}

func parseKittySourceRect(transmit string, s, v int) (x, y, w, h int) {
	control, ok := firstKittyControl(transmit)
	if !ok {
		return 0, 0, s, v
	}
	w, h = s, v
	for _, token := range strings.Split(control, ",") {
		key, val, cut := strings.Cut(token, "=")
		if !cut {
			continue
		}
		switch key {
		case "x":
			x, _ = strconv.Atoi(val)
		case "y":
			y, _ = strconv.Atoi(val)
		case "w":
			w, _ = strconv.Atoi(val)
		case "h":
			h, _ = strconv.Atoi(val)
		}
	}
	if w <= 0 {
		w = s
	}
	if h <= 0 {
		h = v
	}
	return x, y, w, h
}

func rewriteKittyTransmit(transmit string, imageID uint32, cellsX, cellsY, srcX, srcY, srcW, srcH int) (string, error) {
	idx := strings.Index(transmit, "\x1b_G")
	if idx < 0 {
		return "", errors.New("kitty: no control sequence")
	}
	semi := strings.IndexByte(transmit[idx:], ';')
	if semi < 0 {
		return "", errors.New("kitty: malformed transmit")
	}
	semi += idx
	control := transmit[idx+3 : semi]
	tokens := strings.Split(control, ",")
	out := make([]string, 0, len(tokens)+4)
	foundID := false
	for _, token := range tokens {
		key, _, cut := strings.Cut(token, "=")
		switch {
		case cut && key == "i":
			foundID = true
			out = append(out, "i="+strconv.FormatUint(uint64(imageID), 10))
		case cut && key == "c" && cellsX > 0:
			out = append(out, "c="+strconv.Itoa(cellsX))
		case cut && key == "r" && cellsY > 0:
			out = append(out, "r="+strconv.Itoa(cellsY))
		case cut && (key == "x" || key == "y" || key == "w" || key == "h"):
		default:
			out = append(out, token)
		}
	}
	if !foundID {
		out = append(out, "i="+strconv.FormatUint(uint64(imageID), 10))
	}
	out = append(out,
		"x="+strconv.Itoa(srcX),
		"y="+strconv.Itoa(srcY),
		"w="+strconv.Itoa(srcW),
		"h="+strconv.Itoa(srcH))
	return transmit[:idx+3] + strings.Join(out, ",") + transmit[semi:], nil
}

func formatGraphicsOverlay(placements []inlinePlacement, prevKittyIDs []uint32) (string, []uint32) {
	if len(placements) == 0 && len(prevKittyIDs) == 0 {
		return "", nil
	}
	activeKitty := make(map[uint32]struct{}, len(placements))
	nextKittyIDs := make([]uint32, 0, len(placements))
	for _, p := range placements {
		if p.Protocol == ProtoKitty && p.ImageID != 0 {
			activeKitty[p.ImageID] = struct{}{}
			nextKittyIDs = append(nextKittyIDs, p.ImageID)
		}
	}
	var b strings.Builder
	for _, id := range prevKittyIDs {
		if _, keep := activeKitty[id]; !keep {
			fmt.Fprintf(&b, "\x1b_Ga=d,d=i,i=%d,q=2\x1b\\", id)
		}
	}
	for _, p := range placements {
		fmt.Fprintf(&b, "\x1b7\x1b[%d;%dH%s\x1b8", p.Y+1, p.X+1, p.Text)
	}
	return b.String(), nextKittyIDs
}
