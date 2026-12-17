package installer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
)

// Image is the Lanvoy machine image the installer carries, as its medium
// describes it beside the compressed image.
type Image struct {
	Version string `json:"version"`
	Size    int64  `json:"size"`   // Bytes, uncompressed.
	SHA256  string `json:"sha256"` // Of the uncompressed image.
}

// tail is what the installer clears at a disk's end before it writes: a
// partition table's backup copy lives there, and an old one would
// contradict the image's.
const tail = 1 << 20

// chunk is how much the installer writes or reads at once.
const chunk = 4 << 20

// Write writes the uncompressed image from r onto the disk at path, calling
// progress with the bytes written so far, then reads the disk back and
// checks it against the image's SHA-256.
func Write(ctx context.Context, r io.Reader, img Image, path string, progress func(int64)) error {
	disk, err := os.OpenFile(path, os.O_RDWR|os.O_EXCL, 0) //nolint:gosec // The disk the person chose.
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}
	defer func() { _ = disk.Close() }()
	size, err := disk.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	if size < img.Size {
		return fmt.Errorf("%s holds %d bytes; the image needs %d", path, size, img.Size)
	}
	if size >= img.Size+tail {
		if _, err := disk.WriteAt(make([]byte, tail), size-tail); err != nil {
			return fmt.Errorf("clear the end of %s: %w", path, err)
		}
	}
	if _, err := disk.Seek(0, io.SeekStart); err != nil {
		return err
	}
	// Large writes, through Write alone, so no file method picks smaller ones.
	written, err := io.CopyBuffer(struct{ io.Writer }{disk}, &counter{ctx: ctx, r: io.LimitReader(r, img.Size+1), progress: progress},
		make([]byte, chunk))
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	if written != img.Size {
		return fmt.Errorf("the image holds %d bytes, not the %d its medium says", written, img.Size)
	}
	if err := disk.Sync(); err != nil {
		return fmt.Errorf("finish writing %s: %w", path, err)
	}
	return verify(disk, img)
}

// verify reads the image's length back from the disk and compares its
// SHA-256 with the image's.
func verify(disk *os.File, img Image) error {
	if _, err := disk.Seek(0, io.SeekStart); err != nil {
		return err
	}
	sum := sha256.New()
	if _, err := io.CopyBuffer(sum, struct{ io.Reader }{io.LimitReader(disk, img.Size)}, make([]byte, chunk)); err != nil {
		return fmt.Errorf("read back %s: %w", disk.Name(), err)
	}
	if got := hex.EncodeToString(sum.Sum(nil)); got != img.SHA256 {
		return errors.New("what the disk holds differs from the image: the disk or the installer's medium may be failing")
	}
	return nil
}

// counter passes bytes through, telling progress how many have gone, and
// stops when its context ends.
type counter struct {
	ctx      context.Context //nolint:containedctx // The copy's own.
	r        io.Reader
	done     int64
	progress func(int64)
}

func (c *counter) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := c.r.Read(p)
	c.done += int64(n)
	if c.progress != nil && n > 0 {
		c.progress(c.done)
	}
	return n, err
}
