package gallery

import (
	"bytes"
	"encoding/binary"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
)

// dummyJPEG builds only what the metadata reader looks at: make, model and the
// original date in the Exif sub-directory.
func dummyJPEG(order binary.ByteOrder) []byte {
	t := make([]byte, 100)
	copy(t, "II")
	if order == binary.BigEndian {
		copy(t, "MM")
	}
	order.PutUint16(t[2:], 42)
	order.PutUint32(t[4:], 8)
	entry := func(at int, tag, kind uint16, count, value uint32) {
		order.PutUint16(t[at:], tag)
		order.PutUint16(t[at+2:], kind)
		order.PutUint32(t[at+4:], count)
		order.PutUint32(t[at+8:], value)
	}
	order.PutUint16(t[8:], 3)
	entry(10, tagMake, 2, 5, 50)
	entry(22, tagModel, 2, 3, 0)
	copy(t[30:], "X1\x00") // short values sit in the entry
	entry(34, tagExifIFD, 4, 1, 60)
	copy(t[50:], "Acme\x00")
	order.PutUint16(t[60:], 1)
	entry(62, tagDateOriginal, 2, 20, 78)
	copy(t[78:], "2019:02:03 04:05:06\x00")
	body := append([]byte("Exif\x00\x00"), t...)
	out := []byte{0xFF, 0xD8, 0xFF, 0xE1, 0, byte(len(body) + 2)}
	return append(append(out, body...), 0xFF, 0xD9)
}

func TestMediaMetaSmoke(t *testing.T) {
	file := filepath.Join(t.TempDir(), "a.jpg")
	want := mediaMeta{"Acme", "X1", "ok", "2019-02-03 04:05:06", "exif"}
	for _, order := range []binary.ByteOrder{binary.LittleEndian, binary.BigEndian} {
		if err := os.WriteFile(file, dummyJPEG(order), 0o644); err != nil {
			t.Fatal(err)
		}
		got, err := readMediaMeta(file)
		if err != nil || got != want {
			t.Fatalf("%v: got %+v, %v", order, got, err)
		}
	}
	// damaged files must never stop the program
	good, r := dummyJPEG(binary.LittleEndian), rand.New(rand.NewSource(1))
	for i := 0; i < 20000; i++ {
		bad := append([]byte(nil), good...)
		for j := r.Intn(8); j >= 0; j-- {
			bad[r.Intn(len(bad))] = []byte{0, 1, 0x7F, 0xFF, byte(r.Intn(256))}[r.Intn(5)]
		}
		if i%3 == 0 {
			bad = bad[:r.Intn(len(bad))]
		}
		block, _ := jpegExif(bytes.NewReader(bad))
		exifTags(block)
		exifTags(bad)
	}
}

func TestIndexRecordsMetadata(t *testing.T) {
	dir := t.TempDir()
	media, dbFile := filepath.Join(dir, "media"), filepath.Join(dir, "gallery.db")
	if err := os.MkdirAll(filepath.Join(media, "alice"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(media, "alice", "a.jpg"), dummyJPEG(binary.BigEndian), 0o644); err != nil {
		t.Fatal(err)
	}
	o := indexOptions{Media: media, DB: dbFile, Apply: true}
	for run, want := range []int{1, 0} {
		rep, err := buildIndex(o)
		if err != nil || rep.Metadata.Read != want {
			t.Fatalf("run %d: %+v, %v", run, rep.Metadata, err)
		}
	}
	db, err := OpenDB(dbFile)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	months, err := db.YearMonths("")
	if err != nil || len(months) != 1 || months[0] != "2019-02" || !db.hasDevices {
		t.Fatalf("months %v, devices %v, %v", months, db.hasDevices, err)
	}
}
