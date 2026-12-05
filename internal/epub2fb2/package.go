package epub2fb2

import (
	"archive/zip"
	"compress/flate"
	"encoding/xml"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"

	"golang.org/x/net/html"
)

// epubPackage is an opened EPUB: what the OPF, the nav document or NCX say
// about the book, and budgeted access to the archive's files. All paths are
// archive paths, resolved and checked to stay inside the archive.
type epubPackage struct {
	Version         string
	Meta            opfMeta
	Spine           []spineItem
	TOC             []tocEntry
	NavPath         string
	Landmarks       map[string][]string
	CoverImagePath  string
	FixedLayout     bool
	SkippedItemrefs []string

	lim   Limits
	files map[string]*zip.File
	// folded finds an entry whose name differs only in case from the
	// href naming it, which tools on case-insensitive systems produce.
	folded map[string]*zip.File
	// names holds each entry's own name. Every decision about a resource
	// is made for the entry an href reaches, under this name, never for
	// the spelling of the href.
	names     map[*zip.File]string
	opfPath   string
	mediaType map[string]string
	// declared lists every media type the manifest gives an entry: two
	// items may reach one entry through differently cased hrefs.
	declared map[string][]string
	// obfuscated lists the resources encryption.xml declares as
	// font-obfuscated.
	obfuscated []string

	mu       sync.Mutex
	inflated int64
}

// spineItem is one reading-order document.
type spineItem struct {
	Path, MediaType string
	Linear          bool
}

// tocEntry is one table-of-contents entry; Depth 1 is the top level.
type tocEntry struct {
	Title, Path, Fragment string
	Depth                 int
}

// Media types the package reader tells apart.
const (
	mediaNCX = "application/x-dtbncx+xml"
	mediaOPF = "application/oebps-package+xml"
)

// Encryption algorithms that only obfuscate embedded fonts.
const (
	algIDPFFontObfuscation  = "http://www.idpf.org/2008/embedding"
	algAdobeFontObfuscation = "http://ns.adobe.com/pdf/enc#RC"
)

// fontObfuscation lists the encryption algorithms that only obfuscate
// embedded fonts; anything else in encryption.xml encrypts content.
var fontObfuscation = map[string]bool{
	algIDPFFontObfuscation:  true,
	algAdobeFontObfuscation: true,
}

// Element names of the nav document and the NCX the reader acts on.
const (
	elOL       = "ol"
	elUL       = "ul"
	elNavPoint = "navPoint"
	elNavLabel = "navLabel"
	elText     = "text"
	elLI       = "li"
	elTR       = "tr"
	elBR       = "br"
)

// openPackage opens the archive, refuses unsafe or encrypted ones, and reads
// the container, the OPF, and the nav document or NCX.
func openPackage(r io.ReaderAt, size int64, lim Limits) (*epubPackage, error) {
	lim = lim.withDefaults()
	zr, err := zip.NewReader(r, size)
	switch {
	case errors.Is(err, zip.ErrInsecurePath):
		return nil, fmt.Errorf("%w: %v", ErrUnsafePath, err)
	case err != nil:
		return nil, fmt.Errorf("%w: %v", ErrNotEPUB, err)
	}
	if len(zr.File) > lim.MaxEntries {
		return nil, fmt.Errorf("%w: %d entries, limit %d", ErrTooLarge, len(zr.File), lim.MaxEntries)
	}
	p := &epubPackage{
		lim:       lim,
		files:     make(map[string]*zip.File, len(zr.File)),
		folded:    make(map[string]*zip.File, len(zr.File)),
		names:     make(map[*zip.File]string, len(zr.File)),
		mediaType: map[string]string{},
		declared:  map[string][]string{},
		Landmarks: map[string][]string{},
	}
	for _, f := range zr.File {
		name := strings.ReplaceAll(f.Name, `\`, "/")
		if !isSafeName(name) {
			return nil, fmt.Errorf("%w: entry %q", ErrUnsafePath, f.Name)
		}
		if strings.HasSuffix(name, "/") {
			continue
		}
		name = path.Clean(name)
		// The first entry of a repeated name wins, the way readers pick it.
		if _, dup := p.files[name]; !dup {
			p.files[name] = f
			p.names[f] = name
		}
		if _, dup := p.folded[strings.ToLower(name)]; !dup {
			p.folded[strings.ToLower(name)] = f
		}
	}

	if err := p.checkEncryption(); err != nil {
		return nil, err
	}
	if err := p.readContainer(); err != nil {
		return nil, err
	}
	if err := p.readOPF(); err != nil {
		return nil, err
	}
	if err := p.checkObfuscatedFonts(); err != nil {
		return nil, err
	}
	return p, nil
}

// isSafeName reports whether an entry name stays inside the archive.
func isSafeName(name string) bool {
	if name == "" || strings.ContainsRune(name, 0) || path.IsAbs(name) {
		return false
	}
	if len(name) >= 2 && name[1] == ':' {
		return false // a Windows drive letter
	}
	clean := path.Clean(name)
	return clean != ".." && !strings.HasPrefix(clean, "../")
}

// ReadFile returns an entry's bytes under the entry and total budgets.
func (p *epubPackage) ReadFile(name string) ([]byte, error) {
	return p.readLimited(name, p.lim.MaxEntryUncompressed)
}

// readDoc reads a document under the per-document bound as well.
func (p *epubPackage) readDoc(name string) ([]byte, error) {
	return p.readLimited(name, min(p.lim.MaxEntryUncompressed, p.lim.MaxDocumentBytes))
}

// has reports whether the archive holds the entry.
func (p *epubPackage) has(name string) bool {
	return p.lookup(name) != nil
}

// lookup finds the entry an href names: the entry of that exact name, or
// else one whose name differs only in case.
func (p *epubPackage) lookup(name string) *zip.File {
	if f, ok := p.files[name]; ok {
		return f
	}
	return p.folded[strings.ToLower(name)]
}

// entry returns the own name of the entry an href names, or "" when the
// archive holds none.
func (p *epubPackage) entry(name string) string {
	if f := p.lookup(name); f != nil {
		return p.names[f]
	}
	return ""
}

// readLimited inflates an entry, counting the bytes actually produced
// against max and the package's remaining total budget. It never trusts the
// sizes the zip headers claim, and stops one byte past the budget.
func (p *epubPackage) readLimited(name string, maxBytes int64) ([]byte, error) {
	if !isSafeName(name) {
		return nil, fmt.Errorf("%w: %q", ErrUnsafePath, name)
	}
	f := p.lookup(path.Clean(name))
	if f == nil {
		return nil, fmt.Errorf("epub2fb2: %s: %w", name, fs.ErrNotExist)
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	remaining := p.lim.MaxTotalUncompressed - p.inflated
	limit := min(maxBytes, remaining)
	if limit < 0 {
		limit = 0
	}

	raw, err := f.OpenRaw()
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrNotEPUB, name, err)
	}
	var src io.Reader
	switch f.Method {
	case zip.Store:
		src = raw
	case zip.Deflate:
		fr := flate.NewReader(raw)
		defer func() { _ = fr.Close() }()
		src = fr
	default:
		return nil, fmt.Errorf("%w: %s: compression method %d", ErrNotEPUB, name, f.Method)
	}

	data, err := io.ReadAll(io.LimitReader(src, limit+1))
	p.inflated += int64(len(data))
	if int64(len(data)) > limit {
		if limit == remaining {
			return nil, fmt.Errorf("%w: the archive inflates past %d bytes", ErrTooLarge, p.lim.MaxTotalUncompressed)
		}
		return nil, fmt.Errorf("%w: %s inflates past %d bytes", ErrTooLarge, name, maxBytes)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrNotEPUB, name, err)
	}
	if crc32.ChecksumIEEE(data) != f.CRC32 {
		return nil, fmt.Errorf("%w: %s: checksum mismatch", ErrNotEPUB, name)
	}
	return data, nil
}

// schemeRe matches a URL scheme at the start of an href.
var schemeRe = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.\-]*:`)

// resolveRef resolves an href found in the file at base into an archive
// path and a fragment. An href with a scheme or a host is external and is
// never resolved; one that climbs out of the archive is ErrUnsafePath. An
// empty path refers to base itself.
func resolveRef(base, href string) (target, fragment string, external bool, err error) {
	href = strings.ReplaceAll(strings.TrimSpace(href), `\`, "/")
	if schemeRe.MatchString(href) || strings.HasPrefix(href, "//") {
		return "", "", true, nil
	}
	ref, frag, _ := strings.Cut(href, "#")
	ref, _, _ = strings.Cut(ref, "?")
	fragment = unescape(frag)
	ref = unescape(ref)
	if ref == "" {
		return base, fragment, false, nil
	}
	var joined string
	if strings.HasPrefix(ref, "/") {
		joined = path.Clean(strings.TrimLeft(ref, "/"))
	} else {
		joined = path.Clean(path.Join(path.Dir(base), ref))
	}
	if !isSafeName(joined) {
		return "", "", false, fmt.Errorf("%w: %q from %s", ErrUnsafePath, href, base)
	}
	return joined, fragment, false, nil
}

// entryFunc names the archive entry a path reaches, exact name first, or
// returns "" when the archive holds none; epubPackage.entry is one.
type entryFunc func(path string) string

// resolveEntry is resolveRef with the target named as the entry it
// reaches, so every reference to one resource is one key. A target the
// archive lacks keeps the href's spelling; the fragment is kept as
// written: ids are case-sensitive. A nil entry resolves nothing.
func resolveEntry(base, href string, entry entryFunc) (target, fragment string, external bool, err error) {
	target, fragment, external, err = resolveRef(base, href)
	if err == nil && !external && entry != nil {
		if e := entry(target); e != "" {
			target = e
		}
	}
	return target, fragment, external, err
}

// unescape percent-decodes a path or fragment, keeping it as it is when the
// escapes are broken.
func unescape(s string) string {
	if u, err := url.PathUnescape(s); err == nil {
		return u
	}
	return s
}

// encryptedResource is one EncryptedData record of encryption.xml.
type encryptedResource struct {
	algorithm string
	hasMethod bool
	uri       string
	hasRef    bool
}

// checkEncryption fails closed: every EncryptedData record must name an
// allowed font-obfuscation algorithm and point at a resource in the
// archive, and an encrypted key means DRM outright. The obfuscated
// resources are kept so checkObfuscatedFonts can make sure they are fonts.
func (p *epubPackage) checkEncryption() error {
	if !p.has("META-INF/encryption.xml") {
		return nil
	}
	data, err := p.readDoc("META-INF/encryption.xml")
	if err != nil {
		return err
	}
	records, err := parseEncryption(data)
	if err != nil {
		return err
	}
	for _, r := range records {
		if !r.hasMethod || !fontObfuscation[r.algorithm] {
			return fmt.Errorf("%w: encryption algorithm %q", ErrDRM, r.algorithm)
		}
		target, _, external, err := resolveRef("", r.uri)
		if strings.TrimSpace(r.uri) == "" || err != nil || external || p.entry(target) == "" {
			return fmt.Errorf("%w: obfuscation of %q, which is no resource in the archive", ErrDRM, r.uri)
		}
		p.obfuscated = append(p.obfuscated, p.entry(target))
	}
	return nil
}

// Elements of encryption.xml the reader acts on.
const (
	encryptedData    = "EncryptedData"
	encryptionMethod = "EncryptionMethod"
	cipherReference  = "CipherReference"
)

// parseEncryption reads the EncryptedData records of encryption.xml.
func parseEncryption(data []byte) ([]encryptedResource, error) {
	data, err := decodeXMLDoc(data)
	if err != nil {
		return nil, fmt.Errorf("%w: unreadable encryption.xml", ErrDRM)
	}
	dec := newXMLDecoder(data)
	var records []encryptedResource
	var cur *encryptedResource
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: unreadable encryption.xml: %v", ErrDRM, err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if cur, err = encryptionStart(t, cur); err != nil {
				return nil, err
			}
		case xml.EndElement:
			if t.Name.Local == encryptedData && cur != nil {
				records = append(records, *cur)
				cur = nil
			}
		}
	}
	if cur != nil {
		return nil, fmt.Errorf("%w: unreadable encryption.xml: an unfinished record", ErrDRM)
	}
	return records, nil
}

// encryptionStart reads a start tag of encryption.xml into the record being
// read, cur, and returns the record being read after it. The structure is
// held to one reading: a record holds at most one method and one cipher
// reference, records do not nest, and neither field stands outside a
// record. Anything else is refused, so a later field can never stand in for
// an earlier one that would have been refused.
func encryptionStart(t xml.StartElement, cur *encryptedResource) (*encryptedResource, error) {
	name := t.Name.Local
	switch name {
	case "EncryptedKey":
		return nil, fmt.Errorf("%w: encryption.xml holds an encrypted key", ErrDRM)
	case encryptedData:
		if cur != nil {
			return nil, fmt.Errorf("%w: encryption.xml nests one record in another", ErrDRM)
		}
		return &encryptedResource{}, nil
	case encryptionMethod, cipherReference:
	default:
		return cur, nil
	}
	if cur == nil {
		return nil, fmt.Errorf("%w: encryption.xml has a %s outside a record", ErrDRM, name)
	}
	if name == encryptionMethod {
		if cur.hasMethod {
			return nil, fmt.Errorf("%w: an encryption.xml record has two methods", ErrDRM)
		}
		cur.hasMethod = true
		cur.algorithm = strings.TrimSpace(attrMap(t.Attr)["Algorithm"])
		return cur, nil
	}
	if cur.hasRef {
		return nil, fmt.Errorf("%w: an encryption.xml record has two cipher references", ErrDRM)
	}
	cur.hasRef = true
	cur.uri = attrMap(t.Attr)["URI"]
	return cur, nil
}

// fontExtensions are the file extensions of font resources.
var fontExtensions = map[string]bool{".otf": true, ".ttf": true, ".woff": true, ".woff2": true, ".otc": true, ".ttc": true}

// checkObfuscatedFonts refuses a book whose obfuscation covers anything but
// a font: an obfuscated chapter or image is unreadable all the same. A
// spine document is read as text whatever its type says, so it is never a
// font.
func (p *epubPackage) checkObfuscatedFonts() error {
	inSpine := make(map[string]bool, len(p.Spine))
	for _, it := range p.Spine {
		inSpine[it.Path] = true
	}
	for _, target := range p.obfuscated {
		if inSpine[target] || !declaredFont(target, p.declared[target]) {
			return fmt.Errorf("%w: %s is obfuscated but is not a font", ErrDRM, target)
		}
	}
	return nil
}

// declaredFont reports whether an entry is a font by every media type the
// manifest gives it, or by its extension when it gives none.
func declaredFont(target string, types []string) bool {
	if len(types) == 0 {
		return isFont(target, "")
	}
	for _, mt := range types {
		if !isFont(target, mt) {
			return false
		}
	}
	return true
}

// genericMediaType is the type tools give a resource they cannot name;
// fonts often come under it.
const genericMediaType = "application/octet-stream"

// isFont reports whether a resource is a font: by its manifest media type,
// or by its extension when the manifest gives no type or only the generic
// one. A specific non-font type is never overridden by the extension.
func isFont(target, mediaType string) bool {
	switch {
	case strings.HasPrefix(mediaType, "font/"), strings.HasPrefix(mediaType, "application/font-"),
		strings.HasPrefix(mediaType, "application/x-font-"), mediaType == "application/vnd.ms-opentype":
		return true
	case mediaType == "" || mediaType == genericMediaType:
		return fontExtensions[strings.ToLower(path.Ext(target))]
	default:
		return false
	}
}

// readContainer finds the OPF through META-INF/container.xml.
func (p *epubPackage) readContainer() error {
	if !p.has("META-INF/container.xml") {
		return fmt.Errorf("%w: no META-INF/container.xml", ErrNotEPUB)
	}
	data, err := p.readDoc("META-INF/container.xml")
	if err != nil {
		return err
	}
	opf, err := findRootfile(data)
	if err != nil {
		return err
	}
	target, _, external, err := resolveRef("", opf)
	if err != nil {
		return err
	}
	if external || !p.has(target) {
		return fmt.Errorf("%w: package document %q is missing", ErrNotEPUB, opf)
	}
	p.opfPath = target
	return nil
}

// findRootfile returns the container's OPF rootfile, or its first rootfile
// when none is typed as an OPF.
func findRootfile(data []byte) (string, error) {
	data, err := decodeXMLDoc(data)
	if err != nil {
		return "", err
	}
	dec := newXMLDecoder(data)
	var first string
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", fmt.Errorf("%w: container.xml: %v", ErrNotEPUB, err)
		}
		el, ok := tok.(xml.StartElement)
		if !ok || el.Name.Local != "rootfile" {
			continue
		}
		attrs := attrMap(el.Attr)
		if strings.EqualFold(strings.TrimSpace(attrs["media-type"]), mediaOPF) {
			return attrs["full-path"], nil
		}
		if first == "" {
			first = attrs["full-path"]
		}
	}
	if strings.TrimSpace(first) == "" {
		return "", fmt.Errorf("%w: container.xml names no package document", ErrNotEPUB)
	}
	return first, nil
}

// readOPF reads the package document and everything it points at.
func (p *epubPackage) readOPF() error {
	data, err := p.readDoc(p.opfPath)
	if err != nil {
		return err
	}
	doc, err := parseOPF(data)
	if err != nil {
		return err
	}
	p.Version, p.Meta, p.FixedLayout = doc.Version, doc.Meta, doc.FixedLayout

	m, err := p.readManifest(doc.Items)
	if err != nil {
		return err
	}
	if id := strings.TrimSpace(doc.SpineTOC); id != "" && m.byID[id] != "" {
		m.ncxPath = m.byID[id]
	}
	p.readSpine(doc.Itemrefs, m.byID)
	p.readCover(doc.CoverID, m.byID)
	if err := p.readGuide(doc.Guide); err != nil {
		return err
	}
	if m.navPath != "" && p.has(m.navPath) {
		p.NavPath = m.navPath
		// The navigation document is the book's own contents page.
		p.addLandmark(landmarkNavDoc, m.navPath)
		if err := p.readNav(m.navPath); err != nil {
			return err
		}
	}
	if len(p.TOC) == 0 && m.ncxPath != "" && p.has(m.ncxPath) {
		return p.readNCX(m.ncxPath)
	}
	return nil
}

// manifest is the resolved manifest: paths by item id, and the nav
// document and NCX it names.
type manifest struct {
	byID             map[string]string
	navPath, ncxPath string
}

// readManifest resolves every manifest href, refusing one that leaves the
// archive. External items are left out: nothing remote is ever fetched.
func (p *epubPackage) readManifest(items []opfItem) (manifest, error) {
	m := manifest{byID: map[string]string{}}
	for _, it := range items {
		target, _, external, err := resolveRef(p.opfPath, it.Href)
		if err != nil {
			return m, err
		}
		if external || strings.TrimSpace(it.Href) == "" {
			continue
		}
		if e := p.entry(target); e != "" {
			target = e
		}
		m.byID[it.ID] = target
		p.mediaType[target] = it.MediaType
		p.declared[target] = append(p.declared[target], it.MediaType)
		props := strings.Fields(it.Properties)
		if hasToken(props, "nav") && m.navPath == "" {
			m.navPath = target
		}
		if hasToken(props, "cover-image") && p.CoverImagePath == "" {
			p.CoverImagePath = target
		}
		if it.MediaType == mediaNCX && m.ncxPath == "" {
			m.ncxPath = target
		}
	}
	return m, nil
}

func hasToken(tokens []string, want string) bool {
	for _, t := range tokens {
		if t == want {
			return true
		}
	}
	return false
}

// readSpine builds the reading order. An itemref that repeats one already
// read, names no manifest item, or points at a file the archive lacks is
// skipped and listed.
func (p *epubPackage) readSpine(refs []opfItemref, byID map[string]string) {
	seen := map[string]bool{}
	for _, ref := range refs {
		target := byID[ref.IDRef]
		if target == "" || seen[target] || !p.has(target) {
			p.SkippedItemrefs = append(p.SkippedItemrefs, ref.IDRef)
			continue
		}
		seen[target] = true
		p.Spine = append(p.Spine, spineItem{Path: target, MediaType: p.mediaType[target], Linear: ref.Linear})
	}
}

// readCover takes the EPUB 2 cover meta when no item carries the EPUB 3
// cover-image property. The meta names a manifest id, or in some books the
// image's href.
func (p *epubPackage) readCover(coverID string, byID map[string]string) {
	if p.CoverImagePath != "" || coverID == "" {
		return
	}
	target := byID[coverID]
	if target == "" {
		if t, _, external, err := resolveRef(p.opfPath, coverID); err == nil && !external {
			target = p.entry(t)
		}
	}
	if target == "" {
		return
	}
	if mt := p.mediaType[target]; mt != "" && !strings.HasPrefix(mt, "image/") {
		return
	}
	p.CoverImagePath = target
}

// readGuide records the EPUB 2 guide references as landmarks.
func (p *epubPackage) readGuide(refs []opfReference) error {
	for _, ref := range refs {
		if ref.Type == "" {
			continue
		}
		target, frag, external, err := resolveEntry(p.opfPath, ref.Href, p.entry)
		if err != nil {
			return err
		}
		if !external {
			p.addLandmark(ref.Type, landmarkTarget(ref.Type, target, frag))
		}
	}
	return nil
}

// landmarkTarget is what a landmark of kind records: the document, or for
// front matter the document and the fragment, which bounds the part it
// names.
func landmarkTarget(kind, doc, frag string) string {
	if frag != "" && slices.Contains(frontLandmarks, kind) {
		return doc + "#" + frag
	}
	return doc
}

func (p *epubPackage) addLandmark(kind, target string) {
	for _, have := range p.Landmarks[kind] {
		if have == target {
			return
		}
	}
	p.Landmarks[kind] = append(p.Landmarks[kind], target)
}

// readNCX reads the EPUB 2 table of contents.
func (p *epubPackage) readNCX(ncxPath string) error {
	data, err := p.readDoc(ncxPath)
	if err != nil {
		return err
	}
	if data, err = decodeXMLDoc(data); err != nil {
		return err
	}
	nr := &ncxReader{p: p, path: ncxPath}
	dec := newXMLDecoder(data)
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%w: NCX: %v", ErrNotEPUB, err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if err := nr.start(t); err != nil {
				return err
			}
		case xml.CharData:
			if nr.inText && len(nr.stack) > 0 {
				nr.stack[len(nr.stack)-1].Title += string(t)
			}
		case xml.EndElement:
			nr.end(t.Name.Local)
		}
	}
}

// ncxReader keeps the navPoint nesting while the NCX is read.
type ncxReader struct {
	p               *epubPackage
	path            string
	stack           []*tocEntry
	emitted         []bool
	inLabel, inText bool
}

func (nr *ncxReader) start(t xml.StartElement) error {
	switch t.Name.Local {
	case elNavPoint:
		nr.stack = append(nr.stack, &tocEntry{Depth: len(nr.stack) + 1})
		nr.emitted = append(nr.emitted, false)
	case elNavLabel:
		nr.inLabel = true
	case elText:
		nr.inText = nr.inLabel
	case "content":
		top := len(nr.stack) - 1
		if top < 0 || nr.emitted[top] {
			return nil
		}
		target, frag, external, err := resolveEntry(nr.path, attrMap(t.Attr)["src"], nr.p.entry)
		if err != nil {
			return err
		}
		if external {
			return nil
		}
		// Emitted at its content element, so a parent comes before its
		// children, in document order.
		cur := nr.stack[top]
		cur.Path, cur.Fragment, cur.Title = target, frag, collapse(cur.Title)
		nr.p.TOC = append(nr.p.TOC, *cur)
		nr.emitted[top] = true
	}
	return nil
}

func (nr *ncxReader) end(name string) {
	switch name {
	case elNavPoint:
		if n := len(nr.stack); n > 0 {
			nr.stack, nr.emitted = nr.stack[:n-1], nr.emitted[:n-1]
		}
	case elNavLabel:
		nr.inLabel = false
	case elText:
		nr.inText = false
	}
}

// readNav reads the EPUB 3 navigation document: the toc nav and the
// landmarks nav.
func (p *epubPackage) readNav(navPath string) error {
	data, err := p.readDoc(navPath)
	if err != nil {
		return err
	}
	root, err := parseHTMLLimited(data, p.lim.MaxHTMLDepth)
	if err != nil {
		return err
	}
	toc, landmarks := findNavs(root)
	for _, nav := range landmarks {
		var walkErr error
		walkElements(nav, func(a *html.Node) bool {
			if a.Data == "a" && walkErr == nil {
				walkErr = p.navLandmark(navPath, a)
			}
			return true
		})
		if walkErr != nil {
			return walkErr
		}
	}
	if toc == nil {
		return nil
	}
	if list := firstList(toc); list != nil {
		return p.navList(navPath, list, 1)
	}
	return nil
}

// findNavs returns the toc nav — the one typed toc, or else the first
// untyped one — and the landmarks navs.
func findNavs(root *html.Node) (toc *html.Node, landmarks []*html.Node) {
	var fallback *html.Node
	walkElements(root, func(n *html.Node) bool {
		if n.Data != "nav" {
			return true
		}
		types := strings.Fields(attr(n, "epub:type") + " " + attr(n, "role"))
		switch {
		case hasToken(types, "toc") || hasToken(types, "doc-toc"):
			if toc == nil {
				toc = n
			}
		case hasToken(types, "landmarks"):
			landmarks = append(landmarks, n)
		case len(types) == 0 && fallback == nil:
			fallback = n
		}
		return false
	})
	if toc == nil {
		toc = fallback
	}
	return toc, landmarks
}

// firstList returns n when it is a list, or the first list inside it.
func firstList(n *html.Node) *html.Node {
	if n.Type == html.ElementNode && (n.Data == elOL || n.Data == elUL) {
		return n
	}
	var found *html.Node
	walkElements(n, func(c *html.Node) bool {
		if found != nil {
			return false
		}
		if c.Data == elOL || c.Data == elUL {
			found = c
			return false
		}
		return true
	})
	return found
}

// navList reads one level of the toc list and recurses into nested lists.
func (p *epubPackage) navList(navPath string, list *html.Node, depth int) error {
	for li := list.FirstChild; li != nil; li = li.NextSibling {
		if li.Type != html.ElementNode || li.Data != elLI {
			continue
		}
		for c := li.FirstChild; c != nil; c = c.NextSibling {
			if c.Type != html.ElementNode {
				continue
			}
			switch c.Data {
			case "a":
				href := attr(c, "href")
				if href == "" {
					continue
				}
				target, frag, external, err := resolveEntry(navPath, href, p.entry)
				if err != nil {
					return err
				}
				if !external {
					p.TOC = append(p.TOC, tocEntry{Title: collapse(textOf(c)), Path: target, Fragment: frag, Depth: depth})
				}
			case elOL, elUL:
				if err := p.navList(navPath, c, depth+1); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// navLandmark records one landmarks link under each of its types.
func (p *epubPackage) navLandmark(navPath string, a *html.Node) error {
	target, frag, external, err := resolveEntry(navPath, attr(a, "href"), p.entry)
	if err != nil {
		return err
	}
	if external {
		return nil
	}
	for _, kind := range strings.Fields(strings.ToLower(attr(a, "epub:type"))) {
		p.addLandmark(kind, landmarkTarget(kind, target, frag))
	}
	return nil
}
