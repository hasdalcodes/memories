// Package xmp reads and updates the few XMP properties the app manages
// (title, description, keywords, capture date, GPS) while keeping everything
// else in an existing packet untouched.
package xmp

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
)

// A minimal XML tree that round-trips prefixes exactly as written (Go's
// encoder would rewrite namespace declarations, which some readers dislike).

type node struct {
	kind     nodeKind
	name     string // "prefix:local" or "local" (elements)
	attrs    []attr // elements
	text     string // text, comment, procinst (target + " " + inst), directive
	children []*node
}

type attr struct{ name, value string }

type nodeKind int

const (
	elemNode nodeKind = iota
	textNode
	commentNode
	procNode
	directiveNode
)

const maxDepth = 64

func rawName(n xml.Name) string {
	if n.Space != "" {
		return n.Space + ":" + n.Local
	}
	return n.Local
}

// parse reads an XMP packet (or sidecar file) into a document node.
func parse(b []byte) (*node, error) {
	d := xml.NewDecoder(bytes.NewReader(b))
	d.Strict = false
	doc := &node{kind: elemNode}
	stack := []*node{doc}
	for {
		tok, err := d.RawToken()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("xmp: %w", err)
		}
		top := stack[len(stack)-1]
		switch t := tok.(type) {
		case xml.StartElement:
			if len(stack) > maxDepth {
				return nil, errors.New("xmp: nested too deeply")
			}
			n := &node{kind: elemNode, name: rawName(t.Name)}
			for _, a := range t.Attr {
				n.attrs = append(n.attrs, attr{rawName(a.Name), a.Value})
			}
			top.children = append(top.children, n)
			stack = append(stack, n)
		case xml.EndElement:
			if len(stack) == 1 {
				return nil, errors.New("xmp: unbalanced end tag")
			}
			stack = stack[:len(stack)-1]
		case xml.CharData:
			top.children = append(top.children, &node{kind: textNode, text: string(t)})
		case xml.Comment:
			top.children = append(top.children, &node{kind: commentNode, text: string(t)})
		case xml.ProcInst:
			top.children = append(top.children, &node{kind: procNode, text: t.Target + " " + string(t.Inst)})
		case xml.Directive:
			top.children = append(top.children, &node{kind: directiveNode, text: string(t)})
		}
	}
	if len(stack) != 1 {
		return nil, errors.New("xmp: unclosed element")
	}
	return doc, nil
}

func (n *node) write(w *bytes.Buffer) {
	switch n.kind {
	case textNode:
		xml.EscapeText(w, []byte(n.text))
	case commentNode:
		w.WriteString("<!--" + n.text + "-->")
	case procNode:
		w.WriteString("<?" + n.text + "?>")
	case directiveNode:
		w.WriteString("<!" + n.text + ">")
	case elemNode:
		if n.name == "" { // document
			for _, c := range n.children {
				c.write(w)
			}
			return
		}
		w.WriteString("<" + n.name)
		for _, a := range n.attrs {
			w.WriteString(" " + a.name + `="`)
			escapeAttr(w, a.value)
			w.WriteString(`"`)
		}
		if len(n.children) == 0 {
			w.WriteString("/>")
			return
		}
		w.WriteString(">")
		for _, c := range n.children {
			c.write(w)
		}
		w.WriteString("</" + n.name + ">")
	}
}

func escapeAttr(w *bytes.Buffer, s string) {
	var b bytes.Buffer
	xml.EscapeText(&b, []byte(s))
	w.WriteString(strings.ReplaceAll(b.String(), `"`, "&#34;"))
}

func (n *node) attr(name string) (string, bool) {
	for _, a := range n.attrs {
		if a.name == name {
			return a.value, true
		}
	}
	return "", false
}

func (n *node) setAttr(name, value string) {
	for i := range n.attrs {
		if n.attrs[i].name == name {
			n.attrs[i].value = value
			return
		}
	}
	n.attrs = append(n.attrs, attr{name, value})
}

// textContent concatenates the node's direct text children.
func (n *node) textContent() string {
	var s strings.Builder
	for _, c := range n.children {
		if c.kind == textNode {
			s.WriteString(c.text)
		}
	}
	return s.String()
}

func (n *node) elems() []*node {
	var out []*node
	for _, c := range n.children {
		if c.kind == elemNode {
			out = append(out, c)
		}
	}
	return out
}

// scope maps prefixes to namespace URIs while walking down the tree.
type scope map[string]string

func (s scope) with(n *node) scope {
	var out scope
	for _, a := range n.attrs {
		p, ok := strings.CutPrefix(a.name, "xmlns:")
		if !ok {
			if a.name != "xmlns" {
				continue
			}
			p = ""
		}
		if out == nil {
			out = scope{}
			for k, v := range s {
				out[k] = v
			}
		}
		out[p] = a.value
	}
	if out == nil {
		return s
	}
	return out
}

// resolve splits a raw "prefix:local" name into (namespace URI, local).
func (s scope) resolve(raw string) (string, string) {
	p, local, ok := strings.Cut(raw, ":")
	if !ok {
		return s[""], raw
	}
	return s[p], local
}

// visit calls fn for every element with its namespace scope; fn returning
// false skips the element's children.
func visit(n *node, s scope, fn func(*node, scope) bool) {
	for _, c := range n.children {
		if c.kind != elemNode {
			continue
		}
		cs := s.with(c)
		if fn(c, cs) {
			visit(c, cs, fn)
		}
	}
}
