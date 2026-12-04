// TachyonikProxy
// SPDX-FileCopyrightText: 2026 Tachyonik GmbH
// SPDX-License-Identifier: AGPL-3.0-or-later

// Reading the console's collections, paged or not, in either of the two shapes
// Rapid7's API document gives them.
//
// The document contradicts itself: its prose on paging shows a page as
// {"resources": […], "page": {"totalResources": …}}, its schemas (PagedModel…,
// CollectionModel…) as {"content": […], "page": {"totalElements": …}}. Both
// are read. An answer with neither list is refused rather than taken for an
// empty one — read as empty, a console answering in an unexpected shape would
// pass for one with nothing on it.
//
// A paged collection is read page by page until the total the console
// reported; one that changes its total while it is read, keeps paging past it
// or ends short of it is an error, not an answer: a partial list passed on as
// the whole would look complete.

package insightvm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
)

// collection is one answer of a collection endpoint.
type collection struct {
	items []json.RawMessage
	// total is the number of items over all pages; -1 when the answer is not
	// paged (it holds everything).
	total      int
	totalPages int
}

func decodeCollection(body []byte, path string) (*collection, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("the answer to %s is not a collection: %w", path, err)
	}
	list, ok := raw["resources"]
	if !ok {
		list, ok = raw["content"]
	}
	if !ok {
		return nil, fmt.Errorf(`the answer to %s holds neither "resources" nor "content" — not a collection this client knows`, path)
	}
	c := &collection{total: -1}
	if len(list) > 0 && string(list) != "null" {
		if err := json.Unmarshal(list, &c.items); err != nil {
			return nil, fmt.Errorf("the list in the answer to %s could not be read: %w", path, err)
		}
	}
	if pg, ok := raw["page"]; ok && string(pg) != "null" {
		var m struct {
			TotalPages     *int `json:"totalPages"`
			TotalResources *int `json:"totalResources"`
			TotalElements  *int `json:"totalElements"`
		}
		if err := json.Unmarshal(pg, &m); err != nil {
			return nil, fmt.Errorf("the page in the answer to %s could not be read: %w", path, err)
		}
		switch {
		case m.TotalResources != nil:
			c.total = *m.TotalResources
		case m.TotalElements != nil:
			c.total = *m.TotalElements
		default:
			return nil, fmt.Errorf("the page in the answer to %s states no total", path)
		}
		if m.TotalPages != nil {
			c.totalPages = *m.TotalPages
		}
	}
	return c, nil
}

// readAll calls each for every item of the collection at path, page by page
// (sort as the API's sort parameter, "" for none), and returns the total.
// what names the items in errors ("assets", "the findings of asset 5").
func (c *Client) readAll(ctx context.Context, path, sort, what string, each func(json.RawMessage) error) (int, error) {
	total, count := -1, 0
	for n := 0; ; n++ {
		q := url.Values{}
		q.Set("page", strconv.Itoa(n))
		q.Set("size", strconv.Itoa(pageSize))
		if sort != "" {
			q.Set("sort", sort)
		}
		body, err := c.get(ctx, path, q)
		if err != nil {
			return 0, err
		}
		p, err := decodeCollection(body, path)
		if err != nil {
			return 0, err
		}
		if p.total < 0 {
			// Not paged: this answer is the whole collection.
			for _, it := range p.items {
				if err := each(it); err != nil {
					return 0, err
				}
			}
			return len(p.items), nil
		}
		if total < 0 {
			total = p.total
		} else if p.total != total {
			return 0, fmt.Errorf("the %s changed while they were read (%d, then %d) — try again", what, total, p.total)
		}
		for _, it := range p.items {
			if err := each(it); err != nil {
				return 0, err
			}
			count++
		}
		if len(p.items) == 0 || n+1 >= p.totalPages {
			break
		}
		// A console that keeps paging past its own total is not one to
		// follow indefinitely.
		if count >= total {
			return 0, fmt.Errorf("the console kept paging past its total of %d %s", total, what)
		}
	}
	if count != total {
		return 0, fmt.Errorf("the console reports %d %s but returned %d — the list is incomplete", total, what, count)
	}
	return total, nil
}

// getObject reads a single resource (no collection) into v.
func (c *Client) getObject(ctx context.Context, path string, v interface{}) error {
	body, err := c.get(ctx, path, url.Values{})
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, v); err != nil {
		return fmt.Errorf("the answer to %s could not be read: %w", path, err)
	}
	return nil
}
