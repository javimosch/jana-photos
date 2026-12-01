package gallery

// Camera make and model (device filter) and capture date (see dates.go), recorded
// once per content. JPEG metadata is read here; video metadata needs ffprobe, which
// comes with the ffmpeg that video thumbnails already need. Other formats get a row
// saying there is nothing to read.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path"
	"regexp"
	"strings"
	"time"
)

type mediaMeta struct {
	Make, Model, Status string // status: ok, unsupported or error
	Taken, Source       string // source: exif, video or ""
}

var errNoFfprobe = errors.New("ffprobe is not installed")

func cleanTag(v string) string {
	v = strings.ToValidUTF8(strings.Join(strings.Fields(strings.ReplaceAll(v, "\x00", " ")), " "), "\uFFFD")
	if strings.Trim(v, "-?") == "" {
		return ""
	}
	return v
}

var exifTime = regexp.MustCompile(`^((?:19|20)\d\d):(\d\d):(\d\d)(?: (\d\d:\d\d:\d\d))?`)

func exifDate(v string) string {
	m := exifTime.FindStringSubmatch(v)
	if m == nil {
		return ""
	}
	clock := m[4]
	if clock == "" {
		clock = "00:00:00"
	}
	return m[1] + "-" + m[2] + "-" + m[3] + " " + clock
}

// jpegExif returns the TIFF block of a JPEG's EXIF segment, or nil if it has none.
func jpegExif(r io.Reader) ([]byte, error) {
	in := bufio.NewReader(r)
	var start [2]byte
	if _, err := io.ReadFull(in, start[:]); err != nil || start != [2]byte{0xFF, 0xD8} {
		return nil, errors.New("not a JPEG")
	}
	for {
		b, err := in.ReadByte()
		if err != nil || b != 0xFF {
			return nil, nil
		}
		marker := byte(0xFF)
		for marker == 0xFF && err == nil { // fill bytes
			marker, err = in.ReadByte()
		}
		if err != nil || marker == 0xDA || marker == 0xD9 { // image data or end
			return nil, nil
		}
		if marker == 0x01 || marker >= 0xD0 && marker <= 0xD7 {
			continue
		}
		var size [2]byte
		if _, err := io.ReadFull(in, size[:]); err != nil {
			return nil, nil
		}
		n := int(binary.BigEndian.Uint16(size[:])) - 2
		if n < 0 {
			return nil, nil
		}
		data := make([]byte, n)
		if _, err := io.ReadFull(in, data); err != nil {
			return nil, nil
		}
		if marker == 0xE1 && bytes.HasPrefix(data, []byte("Exif\x00\x00")) {
			return data[6:], nil
		}
	}
}

const (
	tagMake         = 0x010F
	tagModel        = 0x0110
	tagDateTime     = 0x0132
	tagExifIFD      = 0x8769
	tagDateOriginal = 0x9003
)

// exifTags reads make, model and dates. A damaged block gives what can be read:
// every offset comes from the file, so each is checked.
func exifTags(t []byte) map[uint16]string {
	out := map[uint16]string{}
	if len(t) < 8 {
		return out
	}
	var order binary.ByteOrder
	switch string(t[:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return out
	}
	var read func(offset uint32, main bool)
	read = func(offset uint32, main bool) {
		at := uint64(offset)
		if at+2 > uint64(len(t)) {
			return
		}
		count := int(order.Uint16(t[at:]))
		for i := 0; i < count; i++ {
			e := at + 2 + uint64(i)*12
			if e+12 > uint64(len(t)) {
				return
			}
			tag, kind, n := order.Uint16(t[e:]), order.Uint16(t[e+2:]), uint64(order.Uint32(t[e+4:]))
			if tag == tagExifIFD && main {
				read(order.Uint32(t[e+8:]), false) // one level only: no loops
				continue
			}
			wanted := main && (tag == tagMake || tag == tagModel || tag == tagDateTime) || !main && tag == tagDateOriginal
			if !wanted || kind != 2 { // ASCII
				continue
			}
			from := e + 8 // up to four bytes sit in the entry itself
			if n > 4 {
				from = uint64(order.Uint32(t[e+8:]))
			}
			if from+n > uint64(len(t)) {
				continue
			}
			v, _, _ := strings.Cut(string(t[from:from+n]), "\x00")
			out[tag] = v
		}
	}
	read(order.Uint32(t[4:]), true)
	return out
}

var videoTime = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d`)

func videoMeta(full string) (mediaMeta, error) {
	probe, err := exec.LookPath("ffprobe")
	if err != nil {
		return mediaMeta{}, errNoFfprobe
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, probe, "-v", "error", "-show_entries", "format_tags", "-of", "json", full).Output()
	var reply struct {
		Format struct {
			Tags map[string]string `json:"tags"`
		} `json:"format"`
	}
	if err == nil {
		err = json.Unmarshal(out, &reply)
	}
	if ctx.Err() != nil {
		return mediaMeta{}, errors.New("ffprobe took too long")
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() > 0 {
		return mediaMeta{Status: "error"}, nil // it ran and could not read the file
	}
	if err != nil {
		return mediaMeta{}, err
	}
	tags := map[string]string{}
	for k, v := range reply.Format.Tags {
		tags[strings.ToLower(k)] = v
	}
	first := func(keys ...string) string {
		for _, k := range keys {
			if v := cleanTag(tags[k]); v != "" {
				return v
			}
		}
		return ""
	}
	m := mediaMeta{Status: "ok",
		Make:  first("com.android.manufacturer", "com.apple.quicktime.make", "make"),
		Model: first("com.android.model", "com.apple.quicktime.model", "model")}
	if v := tags["creation_time"]; videoTime.MatchString(v) {
		m.Taken, m.Source = v[:10]+" "+v[11:19], "video" // UTC
	}
	return m, nil
}

// readMediaMeta returns an error when the file could not be looked at, so that a
// later run tries again. A file that was read and makes no sense is status error.
func readMediaMeta(full string) (mediaMeta, error) {
	ext := strings.ToLower(path.Ext(full))
	switch {
	case ext == ".jpg" || ext == ".jpeg":
		f, err := os.Open(full)
		if err != nil {
			return mediaMeta{}, err
		}
		defer f.Close()
		block, err := jpegExif(f)
		if err != nil {
			return mediaMeta{Status: "error"}, nil
		}
		tags := exifTags(block)
		m := mediaMeta{Status: "ok", Make: cleanTag(tags[tagMake]), Model: cleanTag(tags[tagModel])}
		taken := tags[tagDateOriginal]
		if taken == "" {
			taken = tags[tagDateTime]
		}
		if m.Taken = exifDate(taken); m.Taken != "" {
			m.Source = "exif"
		}
		return m, nil
	case hasExt(full, videoExts):
		return videoMeta(full)
	}
	return mediaMeta{Status: "unsupported"}, nil
}
