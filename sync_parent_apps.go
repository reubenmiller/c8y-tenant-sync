package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/api/applications"
	"github.com/reubenmiller/go-c8y/v2/pkg/c8y/jsonmodels"
	"github.com/tidwall/gjson"
)

// parentApplication returns the web application which an entry with a
// parent source clones: the application of the parent name (the entry name
// by default) which the owner tenant uses but does not own. foreign is the
// application of the entry name owned by another tenant, already looked up.
func (s *Syncer) parentApplication(ctx context.Context, spec ApplicationSpec, owner string, foreign *jsonmodels.Application) (*jsonmodels.Application, error) {
	name := spec.Source.Parent.Name
	if name == "" {
		name = spec.Name
	}
	parent := foreign
	if name != spec.Name {
		_, other, err := s.hostedApplicationsByName(ctx, name, owner)
		if err != nil {
			return nil, fmt.Errorf("lookup: %w", err)
		}
		parent = other
	}
	if parent == nil {
		return nil, fmt.Errorf("no web application %q of another tenant is available to tenant %s to clone (source.parent): subscribe the tenant to the application of its parent tenant first", name, owner)
	}
	if parent.Get("activeVersionId").String() == "" {
		return nil, fmt.Errorf("the web application %q of tenant %s has no active version to clone", name, parent.Get("owner.tenant.id").String())
	}
	return parent, nil
}

// cloneParentArchive copies the active binary of the parent application to
// a local zip file. A tenant can't download the binary of an application it
// does not own, so the parent application is cloned into the owner tenant
// (the tenant of ctx) first, the active binary of the clone is downloaded and
// the clone is deleted again. The file is named <name>-<version>.zip after
// the manifest.version of the parent application.
//
// cleanupErr is set when the temporary clone could not be deleted (the file
// is still returned).
func (s *Syncer) cloneParentArchive(ctx context.Context, spec ApplicationSpec, parent *jsonmodels.Application) (file ResolvedFile, cleanupErr, err error) {
	clone, err := s.cloneApplication(ctx, parent.ID())
	if err != nil {
		return file, nil, err
	}
	cloneName := clone.Get("name").String()
	defer func() {
		if result := s.Client.Applications.Delete(ctx, clone.Get("id").String(), applications.DeleteOptions{Force: true}); result.Err != nil {
			cleanupErr = fmt.Errorf("delete the temporary clone %q (id %s): %w", cloneName, clone.Get("id").String(), result.Err)
		}
	}()

	binaryID := clone.Get("activeVersionId").String()
	if binaryID == "" {
		return file, nil, fmt.Errorf("the clone %q of the web application %q has no active version", cloneName, parent.Name())
	}

	version := parent.Get("manifest.version").String()
	filename := spec.Name + ".zip"
	if version != "" {
		filename = spec.Name + "-" + version + ".zip"
	}
	dir, err := os.MkdirTemp(s.Resolver.WorkDir, "parent-*")
	if err != nil {
		return file, nil, err
	}
	path := filepath.Join(dir, filename)

	download := s.Client.Applications.DownloadBinary(ctx, clone.Get("id").String(), binaryID)
	if download.Err != nil {
		return file, nil, fmt.Errorf("download the binary of the clone %q: %w", cloneName, download.Err)
	}
	body := download.Data.Reader()
	defer body.Close()
	out, err := os.Create(path)
	if err != nil {
		return file, nil, err
	}
	if _, err := io.Copy(out, body); err != nil {
		_ = out.Close()
		return file, nil, fmt.Errorf("download the binary of the clone %q: %w", cloneName, err)
	}
	if err := out.Close(); err != nil {
		return file, nil, err
	}
	return ResolvedFile{Path: path, Filename: filename, VersionHint: version}, nil, nil
}

// cloneApplication clones an application into the tenant of ctx. Cumulocity
// prefixes the name, key and context path of the clone with "clone".
func (s *Syncer) cloneApplication(ctx context.Context, id string) (gjson.Result, error) {
	resp, err := s.Client.Resty().R().
		SetContext(ctx).
		SetHeader("Accept", "application/json").
		SetResponseBodyUnlimitedReads(true).
		Post("/application/applications/" + url.PathEscape(id) + "/clone")
	if err != nil {
		return gjson.Result{}, fmt.Errorf("clone the web application %s: %w", id, err)
	}
	if resp.StatusCode() >= 300 {
		message := gjson.GetBytes(resp.Bytes(), "message").String()
		if message == "" {
			message = strings.TrimSpace(resp.String())
		}
		hint := ""
		if resp.StatusCode() == http.StatusConflict {
			hint = " (an earlier run may have left a temporary application whose name starts with \"clone\": delete it and run again)"
		}
		return gjson.Result{}, fmt.Errorf("clone the web application %s: %s: %s%s", id, resp.Status(), message, hint)
	}
	clone := gjson.ParseBytes(resp.Bytes())
	if clone.Get("id").String() == "" {
		return gjson.Result{}, fmt.Errorf("clone the web application %s: the response has no application id", id)
	}
	return clone, nil
}
