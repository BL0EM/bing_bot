package main

import (
	_ "embed"
	"encoding/binary"
	"errors"
	"fmt"
)

//go:embed assets/bing_pending.ico
var bingPendingICO []byte

//go:embed assets/bing_done.ico
var bingDoneICO []byte

//go:embed assets/bing_running.ico
var bingRunningICO []byte

//go:embed assets/bing_paused.ico
var bingPausedICO []byte

type icoFrame struct {
	Width    int
	Height   int
	BitCount uint16
	Size     uint32
	Offset   uint32
}

// parseICOFrames parses the ICONDIR header and ICONDIRENTRY array of a standard .ico buffer.
func parseICOFrames(data []byte) ([]icoFrame, error) {
	if len(data) < 6 {
		return nil, errors.New("ico: buffer too short for ICONDIR")
	}
	reserved := binary.LittleEndian.Uint16(data[0:2])
	icoType := binary.LittleEndian.Uint16(data[2:4])
	count := binary.LittleEndian.Uint16(data[4:6])
	if reserved != 0 || icoType != 1 {
		return nil, fmt.Errorf("ico: invalid header (reserved=%d type=%d)", reserved, icoType)
	}
	if count == 0 {
		return nil, errors.New("ico: contains zero images")
	}
	dirEnd := 6 + 16*int(count)
	if len(data) < dirEnd {
		return nil, fmt.Errorf("ico: truncated directory (len=%d need>=%d)", len(data), dirEnd)
	}

	frames := make([]icoFrame, 0, count)
	for i := 0; i < int(count); i++ {
		off := 6 + i*16
		w := int(data[off])
		if w == 0 {
			w = 256
		}
		h := int(data[off+1])
		if h == 0 {
			h = 256
		}
		bitCount := binary.LittleEndian.Uint16(data[off+6 : off+8])
		size := binary.LittleEndian.Uint32(data[off+8 : off+12])
		imgOffset := binary.LittleEndian.Uint32(data[off+12 : off+16])
		if size == 0 {
			return nil, fmt.Errorf("ico: frame %d has zero byte size", i)
		}
		if uint64(imgOffset)+uint64(size) > uint64(len(data)) {
			return nil, fmt.Errorf("ico: frame %d out of bounds (offset=%d size=%d len=%d)", i, imgOffset, size, len(data))
		}
		frames = append(frames, icoFrame{
			Width:    w,
			Height:   h,
			BitCount: bitCount,
			Size:     size,
			Offset:   imgOffset,
		})
	}
	return frames, nil
}

// selectBestICOFrame picks the exact targetPx frame (highest BitCount),
// else the smallest frame >= targetPx for clean downscaling, else the largest frame.
func selectBestICOFrame(frames []icoFrame, targetPx int) (icoFrame, error) {
	if len(frames) == 0 {
		return icoFrame{}, errors.New("ico: no frames to select")
	}
	if targetPx <= 0 {
		targetPx = 16
	}

	var exact *icoFrame
	var larger *icoFrame
	var largest *icoFrame

	for i := range frames {
		f := &frames[i]
		if f.Width == targetPx && f.Height == targetPx {
			if exact == nil || f.BitCount > exact.BitCount {
				exact = f
			}
		}
		if f.Width >= targetPx && f.Height >= targetPx {
			if larger == nil ||
				f.Width < larger.Width ||
				(f.Width == larger.Width && f.BitCount > larger.BitCount) {
				larger = f
			}
		}
		if largest == nil ||
			f.Width > largest.Width ||
			(f.Width == largest.Width && f.BitCount > largest.BitCount) {
			largest = f
		}
	}

	switch {
	case exact != nil:
		return *exact, nil
	case larger != nil:
		return *larger, nil
	default:
		return *largest, nil
	}
}
