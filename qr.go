package main

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// Pure Go ISO/IEC 18004 QR Code (Byte mode, Error Correction Level M, Versions 1..10, up to 213 bytes)
// Zero external dependencies — renders crisp vector SVG directly from the VPS.

type qrVersionSpec struct {
	version    int
	size       int
	totalData  int
	ecPerBlock int
	g1Blocks   int
	g1Data     int
	g2Blocks   int
	g2Data     int
	align      []int
	verBits    uint32 // 18-bit version info for version >= 7
}

var qrSpecsM = []qrVersionSpec{
	{1, 21, 16, 10, 1, 16, 0, 0, nil, 0},
	{2, 25, 28, 16, 1, 28, 0, 0, []int{6, 18}, 0},
	{3, 29, 44, 26, 1, 44, 0, 0, []int{6, 22}, 0},
	{4, 33, 64, 18, 2, 32, 0, 0, []int{6, 26}, 0},
	{5, 37, 86, 24, 2, 43, 0, 0, []int{6, 30}, 0},
	{6, 41, 108, 16, 4, 27, 0, 0, []int{6, 34}, 0},
	{7, 45, 124, 18, 4, 31, 0, 0, []int{6, 22, 38}, 0x07C94},
	{8, 49, 154, 22, 2, 38, 2, 39, []int{6, 24, 42}, 0x085BC},
	{9, 53, 182, 22, 3, 36, 2, 37, []int{6, 26, 46}, 0x09A99},
	{10, 57, 216, 26, 4, 43, 1, 44, []int{6, 28, 50}, 0x0A4D3},
}

// 15-bit format info strings for EC Level M (00), masks 0..7 (already XORed with 0x5412)
var qrFormatBitsM = [8]uint16{
	0x5412, 0x5125, 0x5E7C, 0x5B4B, 0x45F9, 0x40CE, 0x4F97, 0x4AA0,
}

func gfMul(a, b byte) byte {
	var p byte
	for i := 0; i < 8; i++ {
		if b&1 != 0 {
			p ^= a
		}
		hi := a & 0x80
		a <<= 1
		if hi != 0 {
			a ^= 0x1D
		}
		b >>= 1
	}
	return p
}

func rsGeneratorPoly(degree int) []byte {
	poly := []byte{1}
	root := byte(1)
	for i := 0; i < degree; i++ {
		next := make([]byte, len(poly)+1)
		for j := range poly {
			next[j] ^= poly[j]
			next[j+1] ^= gfMul(poly[j], root)
		}
		poly = next
		root = gfMul(root, 2)
	}
	return poly
}

func rsRemainder(data []byte, degree int) []byte {
	gen := rsGeneratorPoly(degree)
	rem := make([]byte, degree)
	for _, b := range data {
		factor := b ^ rem[0]
		copy(rem, rem[1:])
		rem[degree-1] = 0
		for i := 0; i < degree; i++ {
			rem[i] ^= gfMul(gen[i+1], factor)
		}
	}
	return rem
}

type bitBuf struct {
	bits []bool
}

func (bb *bitBuf) appendBits(val uint32, n int) {
	for i := n - 1; i >= 0; i-- {
		bb.bits = append(bb.bits, ((val>>uint(i))&1) != 0)
	}
}

func encodeQRMatrix(text string) ([][]bool, error) {
	raw := []byte(text)
	var spec *qrVersionSpec
	for i := range qrSpecsM {
		s := &qrSpecsM[i]
		// Byte mode header: 4 bits mode + (8 bits len for v1..9, 16 bits for v10)
		ccBits := 8
		if s.version >= 10 {
			ccBits = 16
		}
		neededBits := 4 + ccBits + len(raw)*8
		if neededBits <= s.totalData*8 {
			spec = s
			break
		}
	}
	if spec == nil {
		return nil, errors.New("QR payload exceeds 213-byte limit")
	}

	// 1. Build data codewords
	var bb bitBuf
	bb.appendBits(0x4, 4) // Byte mode indicator
	if spec.version >= 10 {
		bb.appendBits(uint32(len(raw)), 16)
	} else {
		bb.appendBits(uint32(len(raw)), 8)
	}
	for _, b := range raw {
		bb.appendBits(uint32(b), 8)
	}
	capBits := spec.totalData * 8
	for i := 0; i < 4 && len(bb.bits) < capBits; i++ {
		bb.bits = append(bb.bits, false)
	}
	for len(bb.bits)%8 != 0 {
		bb.bits = append(bb.bits, false)
	}
	padBytes := [2]byte{0xEC, 0x11}
	for p := 0; len(bb.bits) < capBits; p++ {
		bb.appendBits(uint32(padBytes[p%2]), 8)
	}

	dataCW := make([]byte, spec.totalData)
	for i := 0; i < spec.totalData; i++ {
		var b byte
		for bit := 0; bit < 8; bit++ {
			b <<= 1
			if bb.bits[i*8+bit] {
				b |= 1
			}
		}
		dataCW[i] = b
	}

	// 2. Split into RS blocks & compute EC codewords
	var dataBlocks [][]byte
	var ecBlocks [][]byte
	pos := 0
	for i := 0; i < spec.g1Blocks; i++ {
		blk := dataCW[pos : pos+spec.g1Data]
		pos += spec.g1Data
		dataBlocks = append(dataBlocks, blk)
		ecBlocks = append(ecBlocks, rsRemainder(blk, spec.ecPerBlock))
	}
	for i := 0; i < spec.g2Blocks; i++ {
		blk := dataCW[pos : pos+spec.g2Data]
		pos += spec.g2Data
		dataBlocks = append(dataBlocks, blk)
		ecBlocks = append(ecBlocks, rsRemainder(blk, spec.ecPerBlock))
	}

	// 3. Interleave data and EC codewords
	maxDataLen := spec.g1Data
	if spec.g2Data > maxDataLen {
		maxDataLen = spec.g2Data
	}
	var finalCW []byte
	for i := 0; i < maxDataLen; i++ {
		for _, blk := range dataBlocks {
			if i < len(blk) {
				finalCW = append(finalCW, blk[i])
			}
		}
	}
	for i := 0; i < spec.ecPerBlock; i++ {
		for _, blk := range ecBlocks {
			finalCW = append(finalCW, blk[i])
		}
	}

	// 4. Prepare matrix & function patterns
	n := spec.size
	mat := make([][]bool, n)
	isFunc := make([][]bool, n)
	for y := 0; y < n; y++ {
		mat[y] = make([]bool, n)
		isFunc[y] = make([]bool, n)
	}
	setFunc := func(x, y int, dark bool) {
		if x >= 0 && x < n && y >= 0 && y < n {
			mat[y][x] = dark
			isFunc[y][x] = true
		}
	}

	// Finder patterns + separators
	drawFinder := func(cx, cy int) {
		for dy := -4; dy <= 4; dy++ {
			for dx := -4; dx <= 4; dx++ {
				xx, yy := cx+dx, cy+dy
				if xx < 0 || xx >= n || yy < 0 || yy >= n {
					continue
				}
				dist := dx
				if dist < 0 {
					dist = -dist
				}
				ay := dy
				if ay < 0 {
					ay = -ay
				}
				if ay > dist {
					dist = ay
				}
				setFunc(xx, yy, dist != 2 && dist != 4)
			}
		}
	}
	drawFinder(3, 3)
	drawFinder(n-4, 3)
	drawFinder(3, n-4)

	// Timing patterns
	for i := 8; i < n-8; i++ {
		setFunc(i, 6, i%2 == 0)
		setFunc(6, i, i%2 == 0)
	}

	// Alignment patterns
	for _, cy := range spec.align {
		for _, cx := range spec.align {
			if (cx == 6 && cy == 6) || (cx == 6 && cy == n-7) || (cx == n-7 && cy == 6) {
				continue
			}
			for dy := -2; dy <= 2; dy++ {
				for dx := -2; dx <= 2; dx++ {
					dist := dx
					if dist < 0 {
						dist = -dist
					}
					ay := dy
					if ay < 0 {
						ay = -ay
					}
					if ay > dist {
						dist = ay
					}
					setFunc(cx+dx, cy+dy, dist != 1)
				}
			}
		}
	}

	// Dark module + reserve format info areas
	setFunc(8, n-8, true)
	for i := 0; i < 9; i++ {
		if i != 6 {
			isFunc[8][i] = true
			isFunc[i][8] = true
		}
	}
	for i := 0; i < 8; i++ {
		isFunc[8][n-1-i] = true
		isFunc[n-1-i][8] = true
	}

	// Version info bits for v >= 7
	if spec.version >= 7 {
		vb := spec.verBits
		for i := 0; i < 18; i++ {
			bit := ((vb >> uint(i)) & 1) != 0
			a := n - 11 + i%3
			b := i / 3
			setFunc(a, b, bit)
			setFunc(b, a, bit)
		}
	}

	// 5. Place data bits in upward/downward zigzag
	bitIdx := 0
	totalBits := len(finalCW) * 8
	upward := true
	for right := n - 1; right >= 1; right -= 2 {
		if right == 6 {
			right = 5
		}
		for step := 0; step < n; step++ {
			y := step
			if upward {
				y = n - 1 - step
			}
			for colOff := 0; colOff < 2; colOff++ {
				x := right - colOff
				if !isFunc[y][x] {
					dark := false
					if bitIdx < totalBits {
						dark = ((finalCW[bitIdx/8] >> uint(7-(bitIdx%8))) & 1) != 0
					}
					mat[y][x] = dark
					bitIdx++
				}
			}
		}
		upward = !upward
	}

	// 6. Apply mask 0 ((x+y)%2 == 0) — clean, fast, universally scannable
	const maskID = 0
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			if !isFunc[y][x] && (x+y)%2 == 0 {
				mat[y][x] = !mat[y][x]
			}
		}
	}

	// 7. Write format info bits for Level M + mask 0
	fb := qrFormatBitsM[maskID]
	for i := 0; i <= 5; i++ {
		mat[8][i] = ((fb >> uint(14-i)) & 1) != 0
	}
	mat[8][7] = ((fb >> 8) & 1) != 0
	mat[8][8] = ((fb >> 7) & 1) != 0
	mat[7][8] = ((fb >> 6) & 1) != 0
	for i := 9; i < 15; i++ {
		mat[14-i][8] = ((fb >> uint(14-i)) & 1) != 0
	}
	for i := 0; i < 8; i++ {
		mat[8][n-1-i] = ((fb >> uint(i)) & 1) != 0
	}
	for i := 0; i < 7; i++ {
		mat[n-1-i][8] = ((fb >> uint(14-i)) & 1) != 0
	}

	return mat, nil
}

func renderQRSVG(text string) (string, error) {
	mat, err := encodeQRMatrix(text)
	if err != nil {
		return "", err
	}
	n := len(mat)
	quiet := 4
	vb := n + quiet*2
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" shape-rendering="crispEdges">`, vb, vb))
	sb.WriteString(`<rect width="100%" height="100%" fill="#ffffff"/>`)
	sb.WriteString(`<path fill="#000000" d="`)
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			if mat[y][x] {
				sb.WriteString(fmt.Sprintf("M%d,%dh1v1h-1z", x+quiet, y+quiet))
			}
		}
	}
	sb.WriteString(`"/></svg>`)
	return sb.String(), nil
}

func (s *Server) handleLocalQR(w http.ResponseWriter, r *http.Request) {
	data := strings.TrimSpace(r.URL.Query().Get("data"))
	if data == "" || len(data) > 213 {
		http.Error(w, "invalid qr data", http.StatusBadRequest)
		return
	}
	svg, err := renderQRSVG(data)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	_, _ = w.Write([]byte(svg))
}
