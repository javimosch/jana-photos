package hub

import "testing"

// The gallery disk's name is a setting; every place that names disks follows it.
func TestGalleryDiskName(t *testing.T) {
	defer func(old string) { galleryDisk = old }(galleryDisk)
	if galleryDisk != "gallery" {
		t.Fatal(galleryDisk)
	}
	for _, bad := range []string{"", "inbox", "a b", "../x", "a,b", "a=b"} {
		if setGalleryDisk(bad) == nil || galleryDisk != "gallery" {
			t.Fatalf("accepted %q", bad)
		}
	}
	if err := setGalleryDisk("disk-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := parseLiveChecks("disk-a=/bin/true"); err == nil {
		t.Fatal("a live check must not take the gallery disk's name")
	}
	if _, err := parseLiveChecks("gallery=/bin/true"); err != nil {
		t.Fatal("the default name is free once another is set:", err)
	}
}
