package main

// Documents attached to an item: manuals and datasheets (PDF or an image)
// uploaded by staff, or links to them elsewhere. Anyone can list and open
// them; manage_inventory adds and removes them.
//
// Files are stored under ./uploads/docs with random names (the uploads
// volume, like photos). The type is decided by sniffing the content, never
// by the name or the type the browser claimed, and the name the uploader's
// file had is only ever shown, never used as a path.

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const (
	docDir      = "./uploads/docs"
	maxDocBytes = 10 * 1024 * 1024 // within defaultBodyLimit and the Caddyfile's 15 MB
)

const (
	DocFile = "file"
	DocLink = "link"
)

// docTypes are the content types a document may have, as sniffed, and the
// extension it is stored under.
var docTypes = map[string]string{
	"application/pdf": ".pdf",
	"image/jpeg":      ".jpg",
	"image/png":       ".png",
	"image/gif":       ".gif",
	"image/webp":      ".webp",
}

// ItemDocument is a manual, datasheet or link attached to an item.
type ItemDocument struct {
	ID           uint      `json:"id"`
	ItemID       uint      `json:"item_id" gorm:"index;not null"`
	Kind         string    `json:"kind"` // DocFile or DocLink
	Title        string    `json:"title"`
	URL          string    `json:"url,omitempty"`           // links only
	StoredName   string    `json:"-"`                       // files only: the name under docDir
	OriginalName string    `json:"original_name,omitempty"` // shown, never used as a path
	ContentType  string    `json:"content_type,omitempty"`
	SizeBytes    int64     `json:"size_bytes,omitempty"`
	AddedBy      string    `json:"added_by"`
	CreatedAt    time.Time `json:"created_at"`
	// StaffOnly documents (invoices, quotes, warranty papers) are listed and
	// opened only by inventory staff. Files start staff-only, links don't.
	StaffOnly bool `json:"staff_only" gorm:"not null"`
}

// docStaffOnly reads the staff_only choice from a form, or the default for
// a document of kind.
func docStaffOnly(value, kind string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "true", "1", "on", "yes":
		return true
	case "false", "0", "off", "no":
		return false
	}
	return kind == DocFile
}

// sniffItemDocument checks an upload is a PDF or a picture by its first bytes
// and returns its content type and the extension to store it with.
func sniffItemDocument(file *multipart.FileHeader) (string, string, error) {
	if file.Size > maxDocBytes {
		return "", "", inputError("That file is too large. Documents can be up to 10MB.")
	}
	f, err := file.Open()
	if err != nil {
		return "", "", inputError("Could not read the uploaded file.")
	}
	defer f.Close()
	head := make([]byte, 512)
	n, err := io.ReadFull(f, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return "", "", inputError("Could not read the uploaded file.")
	}
	ct := http.DetectContentType(head[:n])
	ext, ok := docTypes[ct]
	if !ok {
		return "", "", inputError("Only PDFs and pictures (JPG, PNG, GIF, WEBP) can be attached.")
	}
	return ct, ext, nil
}

// displayName keeps an uploaded file's name readable and harmless: no path,
// no control characters, at most 120 characters.
func displayName(name string) string {
	name = baseName(name)
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '"' {
			return -1
		}
		return r
	}, name)
	if r := []rune(name); len(r) > 120 {
		name = string(r[:120])
	}
	return strings.TrimSpace(name)
}

func randomName(ext string) (string, error) {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return fmt.Sprintf("%d-%s%s", time.Now().Unix(), hex.EncodeToString(b), ext), nil
}

// checkLink accepts only http(s) links with a host.
func checkLink(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || len(raw) > 500 {
		return "", inputError("Give a full web address starting with https://.")
	}
	return u.String(), nil
}

// registerDocumentRoutes adds the document routes. user needs a login:
// opening a file takes an account, and a staff-only one manage_inventory.
func registerDocumentRoutes(user, manage *gin.RouterGroup, db *gorm.DB) {
	// Open or download a document file.
	user.GET("/documents/:id", func(c *gin.Context) {
		id, ok := paramID(c, "id")
		var doc ItemDocument
		if !ok || db.First(&doc, "id = ? AND kind = ?", id, DocFile).Error != nil ||
			(doc.StaffOnly && !currentUser(c).can(PermManageInventory)) {
			c.JSON(404, gin.H{"error": "Document not found."})
			return
		}
		name := baseName(doc.StoredName)
		if name == "" {
			c.JSON(404, gin.H{"error": "Document not found."})
			return
		}
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("Content-Security-Policy", "default-src 'none'; img-src 'self'; sandbox")
		ext := docTypes[doc.ContentType]
		download := doc.OriginalName
		if download == "" || !strings.HasSuffix(strings.ToLower(download), ext) {
			download = strings.TrimSpace(doc.Title) + ext
		}
		disposition := "attachment"
		if strings.HasPrefix(doc.ContentType, "image/") {
			disposition = "inline"
		}
		c.Header("Content-Disposition", fmt.Sprintf(`%s; filename="%s"; filename*=UTF-8''%s`,
			disposition, asciiName(download), url.PathEscape(download)))
		c.Header("Content-Type", doc.ContentType)
		c.File(docDir + "/" + name)
	})

	// Attach a file (multipart: file, title) or a link (JSON: title, url).
	manage.POST("/items/:id/documents", func(c *gin.Context) {
		item, ok := itemFromParam(c, db)
		if !ok {
			return
		}
		me := currentUser(c)
		doc := ItemDocument{ItemID: item.ID, AddedBy: me.Name}
		var stored string
		if strings.HasPrefix(c.ContentType(), "multipart/") {
			form, err := c.MultipartForm()
			if err != nil {
				if bodyTooLarge(err) {
					c.JSON(413, gin.H{"error": "That file is too large. Documents can be up to 10MB."})
					return
				}
				c.JSON(400, gin.H{"error": "Choose a file to attach."})
				return
			}
			files := form.File["file"]
			if len(files) == 0 {
				c.JSON(400, gin.H{"error": "Choose a file to attach."})
				return
			}
			ct, ext, err := sniffItemDocument(files[0])
			if catalogueError(c, "attach document", err) {
				return
			}
			if stored, err = randomName(ext); err != nil {
				c.JSON(500, gin.H{"error": "Could not store the file. Please try again."})
				return
			}
			if err := c.SaveUploadedFile(files[0], docDir+"/"+stored); err != nil {
				log.Printf("catalogue: saving document: %v", err)
				c.JSON(500, gin.H{"error": "Could not store the file. Please try again."})
				return
			}
			doc.Kind, doc.StoredName, doc.ContentType, doc.SizeBytes = DocFile, stored, ct, files[0].Size
			doc.OriginalName = displayName(files[0].Filename)
			if v := form.Value["title"]; len(v) > 0 {
				doc.Title = v[0]
			}
			doc.StaffOnly = docStaffOnly(c.PostForm("staff_only"), DocFile)
			if doc.Title == "" {
				doc.Title = strings.TrimSuffix(doc.OriginalName, ext)
			}
		} else {
			var req struct {
				Title     string `json:"title"`
				URL       string `json:"url"`
				StaffOnly *bool  `json:"staff_only"`
			}
			if err := c.ShouldBindJSON(&req); err != nil {
				c.JSON(400, gin.H{"error": "Could not read the form. Please try again."})
				return
			}
			link, err := checkLink(req.URL)
			if catalogueError(c, "attach link", err) {
				return
			}
			doc.Kind, doc.URL, doc.Title = DocLink, link, req.Title
			doc.StaffOnly = req.StaffOnly != nil && *req.StaffOnly
			if strings.TrimSpace(doc.Title) == "" {
				doc.Title = link
			}
		}
		doc.Title = strings.TrimSpace(doc.Title)
		if r := []rune(doc.Title); len(r) > 120 {
			doc.Title = string(r[:120])
		}
		if doc.Title == "" {
			doc.Title = "Document"
		}
		err := db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Create(&doc).Error; err != nil {
				return err
			}
			return logItemEvent(tx, item.ID, actorFor(me), EventDocAdded, doc.Title, 0)
		})
		if err != nil && stored != "" {
			os.Remove(docDir + "/" + stored)
		}
		if catalogueError(c, "attach document", err) {
			return
		}
		c.JSON(200, gin.H{"message": "Attached " + doc.Title, "document": doc})
	})

	// Who may see a document: {"staff_only": true|false}.
	manage.PUT("/documents/:id", func(c *gin.Context) {
		var req struct {
			StaffOnly *bool `json:"staff_only"`
		}
		id, ok := paramID(c, "id")
		if err := c.ShouldBindJSON(&req); err != nil || req.StaffOnly == nil {
			c.JSON(400, gin.H{"error": "Could not read the form. Please try again."})
			return
		}
		var doc ItemDocument
		if !ok || db.First(&doc, "id = ?", id).Error != nil {
			c.JSON(404, gin.H{"error": "Document not found."})
			return
		}
		me := currentUser(c)
		err := db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Model(&ItemDocument{}).Where("id = ?", doc.ID).Update("staff_only", *req.StaffOnly).Error; err != nil {
				return err
			}
			who := "everyone logged in"
			if *req.StaffOnly {
				who = "staff only"
			}
			return logItemEvent(tx, doc.ItemID, actorFor(me), EventEdited, fmt.Sprintf("Document %s: %s", doc.Title, who), 0)
		})
		if catalogueError(c, "change document", err) {
			return
		}
		c.JSON(200, gin.H{"message": "Saved"})
	})

	manage.DELETE("/documents/:id", func(c *gin.Context) {
		id, ok := paramID(c, "id")
		var doc ItemDocument
		if !ok || db.First(&doc, "id = ?", id).Error != nil {
			c.JSON(404, gin.H{"error": "Document not found."})
			return
		}
		me := currentUser(c)
		err := db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Delete(&ItemDocument{}, "id = ?", doc.ID).Error; err != nil {
				return err
			}
			return logItemEvent(tx, doc.ItemID, actorFor(me), EventEdited, "Removed the document "+doc.Title, 0)
		})
		if catalogueError(c, "remove document", err) {
			return
		}
		if doc.StoredName != "" {
			os.Remove(docDir + "/" + baseName(doc.StoredName))
		}
		c.JSON(200, gin.H{"message": "Document removed"})
	})
}

// asciiName is name with anything outside printable ASCII replaced, for the
// plain filename= of Content-Disposition.
func asciiName(name string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e || r == '"' || r == '\\' {
			return '_'
		}
		return r
	}, name)
}
