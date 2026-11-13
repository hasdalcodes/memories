package xmp

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

const (
	nsX         = "adobe:ns:meta/"
	nsRDF       = "http://www.w3.org/1999/02/22-rdf-syntax-ns#"
	nsDC        = "http://purl.org/dc/elements/1.1/"
	nsEXIF      = "http://ns.adobe.com/exif/1.0/"
	nsPhotoshop = "http://ns.adobe.com/photoshop/1.0/"
	nsXMP       = "http://ns.adobe.com/xap/1.0/"
)

var stdPrefix = map[string]string{nsDC: "dc", nsEXIF: "exif", nsPhotoshop: "photoshop", nsXMP: "xmp"}

type prop struct{ ns, local string }

var (
	pTitle       = prop{nsDC, "title"}
	pDescription = prop{nsDC, "description"}
	pSubject     = prop{nsDC, "subject"}
	pDTO         = prop{nsEXIF, "DateTimeOriginal"}
	pDateCreated = prop{nsPhotoshop, "DateCreated"}
	pCreateDate  = prop{nsXMP, "CreateDate"}
	pLat         = prop{nsEXIF, "GPSLatitude"}
	pLon         = prop{nsEXIF, "GPSLongitude"}
	pAlt         = prop{nsEXIF, "GPSAltitude"}
	pAltRef      = prop{nsEXIF, "GPSAltitudeRef"}
)

// Date is a capture time as written in XMP: wall clock where it was taken
// ("2006-01-02T15:04:05") and, when known, its UTC offset ("+02:00").
type Date struct {
	Local  string
	Offset string
}

// Wall parses Local.
func (d Date) Wall() (time.Time, error) { return time.Parse("2006-01-02T15:04:05", d.Local) }

func (d Date) String() string { return d.Local + d.Offset }

// Props are the managed properties found in a packet.
type Props struct {
	Title, Description       string
	HasTitle, HasDescription bool
	Keywords                 []string
	HasKeywords              bool
	Date                     *Date
	HasGPS                   bool
	Lat, Lon                 float64
}

// Change describes an update; nil fields are left as they are.
type Change struct {
	Title, Description *string   // "" removes the property
	Keywords           *[]string // empty removes the property
	Date               *Date
	GPS                *[2]float64 // lat, lon
	ClearGPS           bool
}

// Empty reports whether c changes nothing.
func (c Change) Empty() bool {
	return c.Title == nil && c.Description == nil && c.Keywords == nil && c.Date == nil && c.GPS == nil && !c.ClearGPS
}

// Read extracts the managed properties from a packet or sidecar.
func Read(b []byte) (Props, error) {
	var p Props
	doc, err := parse(b)
	if err != nil {
		return p, err
	}
	var dates = map[prop]string{}
	visit(doc, scope{}, func(n *node, s scope) bool {
		ns, local := s.resolve(n.name)
		if ns != nsRDF || local != "Description" {
			return true
		}
		get := func(want prop, fn func(value string, el *node)) {
			for _, a := range n.attrs {
				if ans, al := s.resolve(a.name); ans == want.ns && al == want.local && !strings.HasPrefix(a.name, "xmlns") {
					fn(a.value, nil)
				}
			}
			for _, c := range n.elems() {
				cs := s.with(c)
				if cns, cl := cs.resolve(c.name); cns == want.ns && cl == want.local {
					fn(strings.TrimSpace(c.textContent()), c)
				}
			}
		}
		get(pTitle, func(v string, el *node) { p.Title, p.HasTitle = langAlt(v, el, s), true })
		get(pDescription, func(v string, el *node) { p.Description, p.HasDescription = langAlt(v, el, s), true })
		get(pSubject, func(v string, el *node) {
			p.HasKeywords = true
			if el == nil {
				if v != "" {
					p.Keywords = append(p.Keywords, v)
				}
				return
			}
			p.Keywords = append(p.Keywords, listItems(el, s)...)
		})
		for _, d := range []prop{pDTO, pDateCreated, pCreateDate} {
			get(d, func(v string, _ *node) { dates[d] = v })
		}
		var lat, lon string
		get(pLat, func(v string, _ *node) { lat = v })
		get(pLon, func(v string, _ *node) { lon = v })
		if la, ok1 := parseCoord(lat); ok1 {
			if lo, ok2 := parseCoord(lon); ok2 {
				p.HasGPS, p.Lat, p.Lon = true, la, lo
			}
		}
		return false
	})
	for _, d := range []prop{pDTO, pDateCreated, pCreateDate} {
		if v, ok := dates[d]; ok {
			if dt, ok := parseDate(v); ok {
				p.Date = &dt
				break
			}
		}
	}
	return p, nil
}

// langAlt returns the x-default (or first) entry of an rdf:Alt.
func langAlt(v string, el *node, s scope) string {
	if el == nil {
		return v
	}
	var first string
	found := false
	visit(el, s.with(el), func(n *node, ns scope) bool {
		if uri, l := ns.resolve(n.name); uri == nsRDF && l == "li" {
			t := strings.TrimSpace(n.textContent())
			if lang, _ := n.attr("xml:lang"); lang == "x-default" {
				first, found = t, true
			} else if !found && first == "" {
				first = t
			}
			return false
		}
		return true
	})
	return first
}

func listItems(el *node, s scope) []string {
	var out []string
	visit(el, s.with(el), func(n *node, ns scope) bool {
		if uri, l := ns.resolve(n.name); uri == nsRDF && l == "li" {
			if t := strings.TrimSpace(n.textContent()); t != "" {
				out = append(out, t)
			}
			return false
		}
		return true
	})
	return out
}

// parseDate accepts XMP dates: "2023-05-14T10:22:33", with fractional
// seconds, "Z" or "+02:00". Date-only and minute precision are accepted too.
func parseDate(v string) (Date, bool) {
	v = strings.TrimSpace(v)
	off := ""
	if strings.HasSuffix(v, "Z") {
		v, off = v[:len(v)-1], "+00:00"
	} else if i := strings.LastIndexAny(v, "+-"); i > 10 {
		off, v = v[i:], v[:i]
		if len(off) != 6 || off[3] != ':' {
			return Date{}, false
		}
	}
	if i := strings.IndexByte(v, '.'); i > 0 {
		v = v[:i]
	}
	for _, layout := range []string{"2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02"} {
		if t, err := time.Parse(layout, v); err == nil {
			return Date{Local: t.Format("2006-01-02T15:04:05"), Offset: off}, true
		}
	}
	return Date{}, false
}

// parseCoord parses XMP GPS coordinates "DDD,MM.mmmK" or "DDD,MM,SSK" (K =
// N/S/E/W); a plain decimal is accepted too.
func parseCoord(v string) (float64, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, false
	}
	sign := 1.0
	switch v[len(v)-1] {
	case 'S', 's', 'W', 'w':
		sign, v = -1, v[:len(v)-1]
	case 'N', 'n', 'E', 'e':
		v = v[:len(v)-1]
	}
	parts := strings.Split(v, ",")
	if len(parts) > 3 {
		return 0, false
	}
	f := make([]float64, len(parts))
	for i, s := range parts {
		x, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if err != nil {
			return 0, false
		}
		f[i] = x
	}
	deg := f[0]
	if len(f) > 1 {
		deg += f[1] / 60
	}
	if len(f) > 2 {
		deg += f[2] / 3600
	}
	return sign * deg, !math.IsNaN(deg)
}

// FormatCoord writes a coordinate the XMP way ("48,51.50400000N").
func FormatCoord(v float64, lat bool) string {
	ref := "N"
	if !lat {
		ref = "E"
	}
	if v < 0 {
		v = -v
		ref = map[bool]string{true: "S", false: "W"}[lat]
	}
	deg := math.Floor(v)
	min := (v - deg) * 60
	return fmt.Sprintf("%d,%.8f%s", int(deg), min, ref)
}

// Options control how a new packet is framed.
type Options struct {
	Sidecar bool // a standalone .xmp file: no <?xpacket?> wrapper
}

// Update applies c to an existing packet (nil/empty: a new one) and returns
// the new packet. Unknown properties are preserved.
func Update(existing []byte, c Change, o Options) ([]byte, error) {
	var doc *node
	if len(bytes.TrimSpace(existing)) > 0 {
		var err error
		if doc, err = parse(existing); err != nil {
			return nil, err
		}
	} else {
		doc = newDoc(o)
	}
	var descs []*node
	var descScopes []scope
	visit(doc, scope{}, func(n *node, s scope) bool {
		if ns, l := s.resolve(n.name); ns == nsRDF && l == "Description" {
			descs = append(descs, n)
			descScopes = append(descScopes, s)
			return false
		}
		return true
	})
	if len(descs) == 0 {
		// Packet without a description (rare): add one under rdf:RDF.
		var rdf *node
		var rs scope
		visit(doc, scope{}, func(n *node, s scope) bool {
			if ns, l := s.resolve(n.name); ns == nsRDF && l == "RDF" && rdf == nil {
				rdf, rs = n, s
				return false
			}
			return true
		})
		if rdf == nil {
			return nil, errors.New("xmp: no rdf:RDF element")
		}
		pre := prefixFor(rs, nsRDF)
		d := &node{kind: elemNode, name: pre + ":Description", attrs: []attr{{pre + ":about", ""}}}
		rdf.children = append(rdf.children, d)
		descs, descScopes = []*node{d}, []scope{rs}
	}

	var drop []prop
	if c.Title != nil {
		drop = append(drop, pTitle)
	}
	if c.Description != nil {
		drop = append(drop, pDescription)
	}
	if c.Keywords != nil {
		drop = append(drop, pSubject)
	}
	if c.Date != nil {
		drop = append(drop, pDTO, pDateCreated, pCreateDate)
	}
	if c.GPS != nil || c.ClearGPS {
		drop = append(drop, pLat, pLon, pAlt, pAltRef)
	}
	for i, d := range descs {
		removeProps(d, descScopes[i], drop)
	}

	d, s := descs[0], descScopes[0].with(descs[0])
	rdfPre := prefixFor(s, nsRDF)
	pre := func(ns string) string {
		if p := prefixFor(s, ns); p != "" {
			return p
		}
		p := stdPrefix[ns]
		for i := 2; ; i++ {
			if _, taken := s[p]; !taken {
				break
			}
			p = stdPrefix[ns] + strconv.Itoa(i)
		}
		d.setAttr("xmlns:"+p, ns)
		s = s.with(&node{attrs: []attr{{"xmlns:" + p, ns}}})
		return p
	}
	addEl := func(el *node) {
		d.children = append(d.children, &node{kind: textNode, text: "\n   "}, el)
	}
	simple := func(p prop, v string) {
		addEl(&node{kind: elemNode, name: pre(p.ns) + ":" + p.local, children: []*node{{kind: textNode, text: v}}})
	}
	li := func(v string, lang bool) *node {
		n := &node{kind: elemNode, name: rdfPre + ":li", children: []*node{{kind: textNode, text: v}}}
		if lang {
			n.attrs = []attr{{"xml:lang", "x-default"}}
		}
		return n
	}
	alt := func(p prop, v string) {
		addEl(&node{kind: elemNode, name: pre(p.ns) + ":" + p.local, children: []*node{
			{kind: elemNode, name: rdfPre + ":Alt", children: []*node{li(v, true)}}}})
	}
	if c.Title != nil && *c.Title != "" {
		alt(pTitle, *c.Title)
	}
	if c.Description != nil && *c.Description != "" {
		alt(pDescription, *c.Description)
	}
	if c.Keywords != nil && len(*c.Keywords) > 0 {
		bag := &node{kind: elemNode, name: rdfPre + ":Bag"}
		for _, k := range *c.Keywords {
			bag.children = append(bag.children, li(k, false))
		}
		addEl(&node{kind: elemNode, name: pre(nsDC) + ":subject", children: []*node{bag}})
	}
	if c.Date != nil {
		v := c.Date.String()
		simple(pDTO, v)
		simple(pDateCreated, v)
		simple(pCreateDate, v)
	}
	if c.GPS != nil {
		simple(pLat, FormatCoord(c.GPS[0], true))
		simple(pLon, FormatCoord(c.GPS[1], false))
	}
	var out bytes.Buffer
	doc.write(&out)
	return out.Bytes(), nil
}

// prefixFor returns a prefix bound to ns in s ("" if none).
func prefixFor(s scope, ns string) string {
	if p := stdPrefix[ns]; p != "" && s[p] == ns {
		return p
	}
	if ns == nsRDF && s["rdf"] == ns {
		return "rdf"
	}
	for p, u := range s {
		if u == ns && p != "" {
			return p
		}
	}
	return ""
}

func removeProps(d *node, s scope, drop []prop) {
	if len(drop) == 0 {
		return
	}
	s = s.with(d)
	match := func(ns, l string) bool {
		for _, p := range drop {
			if p.ns == ns && p.local == l {
				return true
			}
		}
		return false
	}
	attrs := d.attrs[:0]
	for _, a := range d.attrs {
		if !strings.HasPrefix(a.name, "xmlns") {
			if ns, l := s.resolve(a.name); match(ns, l) {
				continue
			}
		}
		attrs = append(attrs, a)
	}
	d.attrs = attrs
	var kept []*node
	for _, c := range d.children {
		if c.kind == elemNode {
			if ns, l := s.with(c).resolve(c.name); match(ns, l) {
				// Also drop the whitespace that indented it.
				if n := len(kept); n > 0 && kept[n-1].kind == textNode && strings.TrimSpace(kept[n-1].text) == "" {
					kept = kept[:n-1]
				}
				continue
			}
		}
		kept = append(kept, c)
	}
	d.children = kept
}

func newDoc(o Options) *node {
	rdfDesc := &node{kind: elemNode, name: "rdf:Description", attrs: []attr{{"rdf:about", ""}}}
	rdf := &node{kind: elemNode, name: "rdf:RDF", attrs: []attr{{"xmlns:rdf", nsRDF}},
		children: []*node{{kind: textNode, text: "\n  "}, rdfDesc, {kind: textNode, text: "\n "}}}
	meta := &node{kind: elemNode, name: "x:xmpmeta", attrs: []attr{{"xmlns:x", nsX}, {"x:xmptk", "memories"}},
		children: []*node{{kind: textNode, text: "\n "}, rdf, {kind: textNode, text: "\n"}}}
	doc := &node{kind: elemNode}
	if !o.Sidecar {
		doc.children = append(doc.children, &node{kind: procNode, text: `xpacket begin="` + bom + `" id="W5M0MpCehiHzreSzNTczkc9d"`}, &node{kind: textNode, text: "\n"})
	}
	doc.children = append(doc.children, meta, &node{kind: textNode, text: "\n"})
	if !o.Sidecar {
		doc.children = append(doc.children, &node{kind: procNode, text: `xpacket end="w"`})
	}
	return doc
}

// bom marks the start of an XMP packet.
const bom = "\uFEFF"
