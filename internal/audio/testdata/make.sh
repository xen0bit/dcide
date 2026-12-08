#!/bin/sh
# Regenerates this folder's fixtures with ffmpeg. Run from this folder.
# tone.*: one second of 440 Hz at half scale (RMS 0.354), stereo 44.1 kHz unless the
# format says otherwise; the tests check length, level and pitch after
# decoding to 16 kHz mono. *+sound.*: the video fixtures of
# ../../d1/video/testdata with that tone (looped) as their sound track.
set -eu
V=../../d1/video/testdata
wave="0.5*sin(2*PI*440*t)"
f() { ffmpeg -v error -y -f lavfi -i "aevalsrc=$wave|$wave:s=44100:d=1" "$@"; }
fm() { ffmpeg -v error -y -f lavfi -i "aevalsrc=$wave:s=44100:d=1" "$@"; }

f -c:a pcm_s16le tone-s16.wav
fm -c:a pcm_s24le tone-s24-mono.wav
f -c:a pcm_f32le -ar 22050 tone-f32.wav
fm -c:a pcm_alaw -ar 8000 tone-alaw.wav
fm -c:a pcm_mulaw -ar 8000 tone-ulaw.wav
f -c:a pcm_s16be tone.aiff
f -c:a flac tone.flac
f -c:a libmp3lame -b:a 64k tone.mp3
f -c:a libvorbis -q:a 2 tone.ogg
f -c:a libopus -b:a 32k tone.opus
f -c:a aac -b:a 64k -f adts tone.aac
f -c:a aac -b:a 64k tone.m4a
f -c:a libopus -b:a 32k tone-opus.mka
f -c:a libvorbis -q:a 2 tone-vorbis.mka
f -c:a flac tone-flac.mka
f -c:a libmp3lame -b:a 64k tone-mp3.mka
f -c:a pcm_s16le tone-pcm.mka
f -c:a pcm_s16be tone-twos.mov

s() { # video, seconds, audio codec args..., output
	in=$1; secs=$2; out=$3; shift 3
	ffmpeg -v error -y -i "$V/$in" -f lavfi -i "aevalsrc=$wave|$wave:s=48000:d=$secs" \
		-map 0:v -map 1:a -c:v copy "$@" "$out"
}
s h264.mp4 3 h264+sound.mp4 -c:a aac -b:a 48k
s vp9.webm 2 vp9+sound.webm -c:a libopus -b:a 24k
s h264.mkv 3 h264+sound.mkv -c:a libvorbis -q:a 1

# speech.wav: a synthetic voice, for the transcriber's tests.
ffmpeg -v error -y -f lavfi -i "flite=text='The quick brown fox jumps over the lazy dog. Please refund my order, I was charged twice.':voice=slt" \
	-ar 16000 -ac 1 -c:a pcm_s16le speech.wav
