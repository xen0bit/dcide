package d1

import (
	"fmt"

	"github.com/xen0bit/dcide/internal/d1/ort"
	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/d1/vision"
)

// Qwen3.5's vision placeholders, which VLX-Decide and clef share with it.
const (
	qwenImageToken = "<|image_pad|>"
	qwenVideoToken = "<|video_pad|>"
	qwenImageID    = 248056
	qwenVideoID    = 248057
)

// qwenRules are how a model built on Qwen3.5 sizes its media: each
// picture's pixels, its video rules, and the most tokens its videos take
// in one request (0: no limit but the row's).
type qwenRules struct {
	model              string
	imageMin, imageMax int
	video              vision.VideoRules
	videoMaxTokens     int
	hidden             int // the vision encoder's row width
}

// qwenMedia is a request's pictures and videos as a Qwen3.5 model reads
// them: the pictures, then the videos, in their order; markup is their
// placeholders, and inputs are the vision encoder's calls, one a picture
// or pair of video frames, in prompt order.
type qwenMedia struct {
	markup string
	inputs []vision.Input
}

// mediaFamily is a marker family that reads pictures and video through a
// Qwen3.5 vision encoder.
type mediaFamily interface {
	markerFamily
	rules() qwenRules
	// rowsWith is rows after media, whose encoded features are features.
	rowsWith(state any, qs []prompt.Named, media qwenMedia, features ort.Tensor) ([]markerRow, error)
}

// qwenPrepare reads a request's media by r.
func qwenPrepare(media []Media, r qwenRules) (qwenMedia, error) {
	var pics, vids []vision.Media
	videoTokens := 0
	for i, md := range media {
		var vm vision.Media
		var err error
		switch {
		case md.Picture != nil:
			vm, err = vision.ImageWithin(md.Picture, r.imageMin, r.imageMax, qwenImageToken)
		case len(md.Frames) > 0 && md.Times != nil:
			vm, err = vision.VideoAt(md.Frames, md.Times, qwenVideoToken)
		case len(md.Frames) > 0:
			vm, err = r.video.Video(md.Frames, md.FPS, qwenVideoToken)
		default:
			err = fmt.Errorf("%w: %s reads pictures and video, not sound", ErrUnsupported, r.model)
		}
		if err != nil {
			return qwenMedia{}, fmt.Errorf("media %d: %w", i, err)
		}
		if vm.Video {
			vids = append(vids, vm)
			videoTokens += vm.Tokens()
		} else {
			pics = append(pics, vm)
		}
	}
	if r.videoMaxTokens > 0 && videoTokens > r.videoMaxTokens {
		return qwenMedia{}, fmt.Errorf("%w: the videos take %d input tokens, over the %d %s spends on video in one request; send fewer or shorter videos", ErrUnsupported, videoTokens, r.videoMaxTokens, r.model)
	}
	var out qwenMedia
	for _, vm := range append(pics, vids...) {
		out.markup += vm.Markup
		out.inputs = append(out.inputs, vm.Inputs...)
	}
	return out, nil
}

// qwenPositions are Qwen3.5's 3D rotary positions (get_rope_index): a text
// token is one past the one before on every axis; a run of placeholders,
// one encoder call's features, all start where the text left off, rising
// by row on the second axis and by column on the third, and the text after
// it starts as far past as the larger of its rows and columns. The ids
// after the first n (padding) carry on as text.
func qwenPositions(ids []int64, n int, inputs []vision.Input) ([]int64, error) {
	total := len(ids)
	pos := make([]int64, 3*total)
	at, next := int64(0), 0
	for i := 0; i < total; {
		if i >= n || (ids[i] != qwenImageID && ids[i] != qwenVideoID) {
			pos[i], pos[total+i], pos[2*total+i] = at, at, at
			at++
			i++
			continue
		}
		if next == len(inputs) {
			return nil, fmt.Errorf("the prompt has more picture placeholders than the media has pictures")
		}
		in := inputs[next]
		next++
		if i+in.Tokens() > n {
			return nil, fmt.Errorf("a picture's %d placeholders run past the prompt", in.Tokens())
		}
		for r := 0; r < in.GH; r++ {
			for c := 0; c < in.GW; c++ {
				k := i + r*in.GW + c
				if ids[k] != ids[i] {
					return nil, fmt.Errorf("a picture has fewer placeholders than its %d features", in.Tokens())
				}
				pos[k], pos[total+k], pos[2*total+k] = at, at+int64(r), at+int64(c)
			}
		}
		i += in.Tokens()
		at += int64(max(in.GH, in.GW))
	}
	if next != len(inputs) {
		return nil, fmt.Errorf("the prompt holds %d pictures' placeholders, and the media %d", next, len(inputs))
	}
	return pos, nil
}
