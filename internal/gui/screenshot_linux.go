//go:build linux

package gui

import (
	"fmt"
	"image"
	"image/png"
	"os"
	"unsafe"

	"github.com/ebitengine/purego"
)

// grabWindow saves X window win (w×h pixels) as a PNG, for --screenshot:
// Tk has no way to picture itself, and XWayland's root window cannot be
// read, but a window of its own can.
func grabWindow(win uint64, w, h int, path string) error {
	lib, err := purego.Dlopen("libX11.so.6", purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		return err
	}
	var (
		openDisplay  func(*byte) uintptr
		closeDisplay func(uintptr) int32
		getImage     func(uintptr, uint64, int32, int32, uint32, uint32, uint64, int32) unsafe.Pointer
		destroyImage func(unsafe.Pointer) int32
	)
	purego.RegisterLibFunc(&openDisplay, lib, "XOpenDisplay")
	purego.RegisterLibFunc(&closeDisplay, lib, "XCloseDisplay")
	purego.RegisterLibFunc(&getImage, lib, "XGetImage")
	purego.RegisterLibFunc(&destroyImage, lib, "XDestroyImage")
	d := openDisplay(nil)
	if d == 0 {
		return fmt.Errorf("cannot open the display")
	}
	defer closeDisplay(d)
	const zPixmap = 2
	xi := getImage(d, win, 0, 0, uint32(w), uint32(h), ^uint64(0), zPixmap)
	if xi == nil {
		return fmt.Errorf("XGetImage failed")
	}
	defer destroyImage(xi)
	// XImage: int width, height, xoffset, format; char *data; int
	// byte_order, bitmap_unit, bitmap_bit_order, bitmap_pad, depth,
	// bytes_per_line, bits_per_pixel; ...
	p := xi
	data := *(*unsafe.Pointer)(unsafe.Add(p, 16))
	stride := int(*(*int32)(unsafe.Add(p, 44)))
	if bpp := *(*int32)(unsafe.Add(p, 48)); bpp != 32 {
		return fmt.Errorf("%d bits per pixel", bpp)
	}
	src := unsafe.Slice((*byte)(data), stride*h)
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			o, i := y*stride+x*4, img.PixOffset(x, y)
			img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = src[o+2], src[o+1], src[o], 255
		}
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if err := png.Encode(f, img); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
