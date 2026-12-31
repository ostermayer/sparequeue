package setup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/ostermayer/sparequeue/internal/fetch"
	"github.com/ostermayer/sparequeue/internal/text"
)

func Lookup(ctx context.Context, client fetch.Client, raw string, budget Budget) (Catalog, error) {
	src, err := ParseSource(raw)
	if err != nil {
		return Catalog{}, err
	}
	c := Catalog{Source: src, Default: -1, License: "unknown"}
	if src.GitHub {
		err = c.github(ctx, client, budget)
	} else {
		err = c.huggingFace(ctx, client, budget)
	}
	if err != nil {
		return Catalog{}, err
	}
	if (src.Quant != "" || src.File != "") && len(c.Models) == 0 {
		return Catalog{}, errors.New("no matching GGUF, try sq model " + src.ID)
	}
	return c, nil
}

func readJSON(ctx context.Context, client fetch.Client, address string, dest any) error {
	b, err := client.Read(ctx, address, 8<<20)
	if err != nil {
		return err
	}
	if json.Unmarshal(b, dest) != nil {
		return errors.New("invalid model catalog")
	}
	return nil
}
func (c *Catalog) huggingFace(ctx context.Context, client fetch.Client, budget Budget) error {
	const api = "https://huggingface.co/api/models"
	var reply struct {
		SHA      string
		CardData struct{ License any }
		Siblings []struct {
			Filename string `json:"rfilename"`
			Size     int64
			LFS      struct{ SHA256 string }
		}
	}
	endpoint := api + "/" + c.Source.ID + "?blobs=true"
	if c.Source.Revision != "" && c.Source.Revision != "main" {
		endpoint = api + "/" + c.Source.ID + "/revision/" + url.PathEscape(c.Source.Revision) + "?blobs=true"
	}
	if err := readJSON(ctx, client, endpoint, &reply); err != nil {
		return err
	}
	if !commit.MatchString(reply.SHA) || len(reply.Siblings) > 10000 {
		return errors.New("invalid Hugging Face revision or file count")
	}
	if name, ok := reply.CardData.License.(string); ok {
		c.License = text.Cut(text.Line(name), 80)
	}
	c.Revision = reply.SHA
	var list []asset
	for _, f := range reply.Siblings {
		address := "https://huggingface.co/" + c.Source.ID + "/resolve/" + reply.SHA + "/" + f.Filename
		list = append(list, asset{f.Filename, f.Size, f.LFS.SHA256, address})
	}
	c.collect(list, budget)
	if len(c.Models) > 0 || c.Source.Quant != "" || c.Source.File != "" {
		return nil
	}
	var alternatives []struct{ ID string }
	filter := url.QueryEscape("base_model:quantized:" + c.Source.ID)
	if err := readJSON(ctx, client, api+"?filter="+filter+"&sort=downloads&direction=-1&limit=5", &alternatives); err != nil {
		return err
	}
	for _, a := range alternatives {
		if v, e := ParseSource(a.ID); e == nil && v.ID == a.ID && len(c.Conversions) < 5 {
			c.Conversions = append(c.Conversions, a.ID)
		}
	}
	return nil
}
func (c *Catalog) github(ctx context.Context, client fetch.Client, budget Budget) error {
	base := "https://api.github.com/repos/" + c.Source.ID
	endpoint := "latest"
	if c.Source.Release != "" {
		endpoint = "tags/" + c.Source.Release
	}
	var reply struct {
		ID     int64
		Tag    string `json:"tag_name"`
		Assets []struct {
			ID     int64
			Name   string
			Size   int64
			Digest string
		}
	}
	if err := readJSON(ctx, client, base+"/releases/"+endpoint, &reply); err != nil {
		return err
	}
	if reply.ID < 1 || !segment.MatchString(reply.Tag) || len(reply.Assets) > 1000 {
		return errors.New("invalid GitHub release")
	}
	var repo struct {
		License struct {
			SPDX string `json:"spdx_id"`
		}
	}
	if readJSON(ctx, client, base, &repo) == nil && segment.MatchString(repo.License.SPDX) {
		c.License = repo.License.SPDX
	}
	c.Revision = fmt.Sprintf("%s (#%d)", reply.Tag, reply.ID)
	var list []asset
	for _, a := range reply.Assets {
		if a.ID < 1 || !segment.MatchString(a.Name) {
			continue
		}
		address := fmt.Sprintf("%s/releases/assets/%d", base, a.ID)
		list = append(list, asset{a.Name, a.Size, strings.TrimPrefix(a.Digest, "sha256:"), address})
	}
	c.collect(list, budget)
	return nil
}
