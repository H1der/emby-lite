package emby

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"emby-lite/internal/collections"
)

// Emby / Jellyfin collection management endpoints:
//
//	POST   /Collections?Name=&Ids=          create a collection (returns {"Id": ...})
//	POST   /Collections/{id}/Items?Ids=     add items
//	DELETE /Collections/{id}/Items?Ids=     remove items
//
// The collections themselves are plain BoxSet items stored in the internal
// "boxsets" library, which is created on demand (see internal/collections).

func (h *Handler) requireCollectionManager(c *gin.Context) bool {
	p := getPrincipal(c)
	if p == nil || (!p.IsAPIKey && (p.User == nil || !p.User.IsAdmin)) {
		jsonErr(c, http.StatusForbidden, "collection management requires an administrator")
		return false
	}
	return true
}

func writeCollectionError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, collections.ErrItemNotFound), errors.Is(err, collections.ErrCollectionNotFound):
		jsonErr(c, http.StatusNotFound, err.Error())
	case errors.Is(err, collections.ErrInvalidItem):
		jsonErr(c, http.StatusBadRequest, err.Error())
	default:
		jsonErr(c, http.StatusInternalServerError, err.Error())
	}
}

// refreshBoxSetAsync fills a collection's TMDB overview and artwork in the background.
func (h *Handler) refreshBoxSetAsync(id string) {
	if h.scraper == nil || !h.scraper.HasCredentials() {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		h.scraper.RefreshBoxSets(ctx, []string{id})
	}()
}

// CreateCollection implements POST /Collections.
func (h *Handler) CreateCollection(c *gin.Context) {
	if !h.requireCollectionManager(c) {
		return
	}
	name := strings.TrimSpace(queryCI(c, "Name"))
	if name == "" {
		jsonErr(c, http.StatusBadRequest, "Name is required")
		return
	}
	id, err := collections.Create(h.db, collections.CreateOptions{
		Name:    name,
		ItemIDs: splitCSV(queryAllCI(c, "Ids")),
	})
	if err != nil {
		writeCollectionError(c, err)
		return
	}
	h.refreshBoxSetAsync(id)
	c.JSON(http.StatusOK, gin.H{"Id": id})
}

// AddToCollection implements POST /Collections/:collectionId/Items.
func (h *Handler) AddToCollection(c *gin.Context) {
	if !h.requireCollectionManager(c) {
		return
	}
	ids := splitCSV(queryAllCI(c, "Ids"))
	if len(ids) == 0 {
		jsonErr(c, http.StatusBadRequest, "Ids is required")
		return
	}
	collectionID := c.Param("collectionId")
	added, err := collections.AddItems(h.db, collectionID, ids)
	if err != nil {
		writeCollectionError(c, err)
		return
	}
	if len(added) > 0 {
		h.refreshBoxSetAsync(collectionID)
	}
	c.Status(http.StatusNoContent)
}

// RemoveFromCollection implements DELETE /Collections/:collectionId/Items.
func (h *Handler) RemoveFromCollection(c *gin.Context) {
	if !h.requireCollectionManager(c) {
		return
	}
	ids := splitCSV(queryAllCI(c, "Ids"))
	if len(ids) == 0 {
		jsonErr(c, http.StatusBadRequest, "Ids is required")
		return
	}
	if _, err := collections.RemoveItems(h.db, c.Param("collectionId"), ids); err != nil {
		writeCollectionError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
