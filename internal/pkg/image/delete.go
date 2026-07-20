package image

import (
	"errors"
	"fmt"
	"os"

	"github.com/warewulf/warewulf/internal/pkg/node"
	"github.com/warewulf/warewulf/internal/pkg/util"
	"github.com/warewulf/warewulf/internal/pkg/wwlog"
)

func Delete(name string) error {
	// validate image names
	if !ValidSource(name) {
		return fmt.Errorf("image name is not valid source: %s", name)
	}

	nodeDB, err := node.New()
	if err != nil {
		return fmt.Errorf("could not open nodeDB: %s", err)
	}

	// check if the deleted images are not used by nodes
	for nodeName, node := range nodeDB.Nodes {
		if node.ImageName == name {
			return fmt.Errorf("image %s is in use by node %s, cannot delete", node.ImageName, nodeName)
		}
	}

	// check if the deleted images are not used by profiles
	for profileName, profile := range nodeDB.NodeProfiles {
		if profile.ImageName == name {
			return fmt.Errorf("image %s is in use by profile %s, cannot delete", profile.ImageName, profileName)
		}
	}

	// delete images
	if err := DeleteSource(name); err != nil {
		return fmt.Errorf("could not remove image source %s: %w", name, err)
	}
	if err := DeleteImage(name); err != nil {
		return fmt.Errorf("could not remove image file %s: %w", name, err)
	}
	wwlog.Info("Deleted image %q", name)

	return nil
}

/*
Delete the chroot of an image
*/
func DeleteSource(name string) error {
	fullPath := SourceDir(name)

	wwlog.Verbose("Removing path: %s", fullPath)
	return os.RemoveAll(fullPath)
}

/*
Delete the image of an image

The uncompressed cpio archive (imageFile) is no longer kept alongside its
compressed form once BuildFsImageCompress finishes, but older images built
before that change, or images compressed as gzip vs. zstd, may still have
any combination of imageFile, imageFile+".gz", and imageFile+".zst" on disk.
Remove whichever of the three actually exist rather than assuming a fixed set.
*/
func DeleteImage(name string) error {
	imageFile := ImageFile(name)
	found := false
	var errs []error
	for _, f := range []string{imageFile, imageFile + ".gz", imageFile + ".zst"} {
		if !util.IsFile(f) {
			continue
		}
		found = true
		wwlog.Verbose("removing %s for image %s", f, name)
		if err := os.Remove(f); err != nil {
			errs = append(errs, fmt.Errorf("problem deleting %s for image %s: %w", f, name, err))
		}
	}
	if !found {
		return fmt.Errorf("image %s of image %s doesn't exist", imageFile, name)
	}
	return errors.Join(errs...)
}
