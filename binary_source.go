package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/inventory/managedobjects"
)

// existingFound reports whether a get-or-create result returned an existing
// resource rather than creating one
func existingFound(meta map[string]any) bool {
	found, ok := meta["found"].(bool)
	return ok && found
}

// isTenantBinaryURL reports whether the url points to a binary stored in
// Cumulocity (inventory binaries API) rather than to an external location
func isTenantBinaryURL(url string) bool {
	return strings.Contains(url, "/inventory/binaries/")
}

// binarySourceChanged reports whether an existing item no longer matches where
// the manifest says its binary comes from, so get-or-create must not leave it
// as is. This catches a switch between linking and uploading (e.g. changing
// github.linkOnly) and a changed link url. The content of an uploaded binary is
// not compared here: configuration files are compared by storedFileMatches,
// software and firmware binaries are only replaced with --replace.
//
//   - desiredURL set (link): changed when the existing url differs
//   - uploading a file: changed when the existing url is not a Cumulocity binary
//   - neither (explicit entry without url): never changed
func binarySourceChanged(existingURL, desiredURL string, uploading bool) bool {
	if desiredURL != "" {
		return existingURL != desiredURL
	}
	if uploading {
		return !isTenantBinaryURL(existingURL)
	}
	return false
}

// tenantBinaryID returns the ID of the binary a url points to when one of the
// hosts serves it. The same ID can be another file in this tenant when the url
// belongs to another tenant, so ok is false then. A url without a host is
// relative to the tenant.
func tenantBinaryID(binaryURL string, hosts ...string) (id string, ok bool) {
	parsed, err := url.Parse(binaryURL)
	if err != nil || !isTenantBinaryURL(parsed.Path) {
		return "", false
	}
	if parsed.Host != "" && !slices.ContainsFunc(hosts, func(host string) bool { return strings.EqualFold(host, parsed.Host) }) {
		return "", false
	}
	id = parsed.Path[strings.LastIndex(parsed.Path, "/")+1:]
	return id, id != ""
}

// errBinaryMissing reports that a binary no longer exists in the tenant
var errBinaryMissing = errors.New("the uploaded file no longer exists")

// openTenantBinary downloads a binary of the tenant, which the caller must
// close. The download is skipped (nil reader) when accept rejects the binary
// by its managed object. A binary which does not exist is errBinaryMissing.
func openTenantBinary(ctx context.Context, client *api.Client, id string, accept func(binary binaryInfo) bool) (io.ReadCloser, error) {
	object := client.ManagedObjects.Get(ctx, id, managedobjects.GetOptions{})
	if object.Err != nil {
		if object.HTTPStatus == http.StatusNotFound {
			return nil, errBinaryMissing
		}
		return nil, fmt.Errorf("get the uploaded file: %w", object.Err)
	}
	info := binaryInfo{Name: object.Data.Name(), Length: -1}
	if length := object.Data.Get("length"); length.Exists() {
		info.Length = length.Int()
	}
	if !accept(info) {
		return nil, nil
	}

	download := client.Binaries.Download(ctx, id)
	if download.Err != nil {
		if download.HTTPStatus == http.StatusNotFound {
			return nil, errBinaryMissing
		}
		return nil, fmt.Errorf("download the uploaded file: %w", download.Err)
	}
	return download.Data.Reader(), nil
}

// binaryInfo describes a binary stored in the tenant
type binaryInfo struct {
	Name string
	// Length is the size in bytes (-1: not known)
	Length int64
}

// storedFileMatches reports whether a binary of the tenant has the same
// content as a local file. The binary is only downloaded when the lengths
// match. A binary which no longer exists does not match.
func storedFileMatches(ctx context.Context, client *api.Client, id, path string) (bool, error) {
	file, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil {
		return false, err
	}

	stored, err := openTenantBinary(ctx, client, id, func(binary binaryInfo) bool {
		return binary.Length < 0 || binary.Length == stat.Size()
	})
	if errors.Is(err, errBinaryMissing) {
		return false, nil
	}
	if err != nil || stored == nil {
		return false, err
	}
	defer stored.Close()
	same, err := sameContent(stored, file)
	if err != nil {
		return false, fmt.Errorf("compare the uploaded file: %w", err)
	}
	return same, nil
}

// sameContent reports whether two readers return the same bytes, without
// holding them in memory
func sameContent(a, b io.Reader) (bool, error) {
	bufA, bufB := make([]byte, 32*1024), make([]byte, 32*1024)
	for {
		nA, errA := io.ReadFull(a, bufA)
		if errA != nil && errA != io.EOF && errA != io.ErrUnexpectedEOF {
			return false, errA
		}
		nB, errB := io.ReadFull(b, bufB)
		if errB != nil && errB != io.EOF && errB != io.ErrUnexpectedEOF {
			return false, errB
		}
		if !bytes.Equal(bufA[:nA], bufB[:nB]) {
			return false, nil
		}
		if errA != nil || errB != nil {
			// Equal and shorter than the buffer: both ended
			return true, nil
		}
	}
}
