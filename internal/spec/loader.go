package spec

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

const jsonAPIType = "application/vnd.api+json"

var pathParam = regexp.MustCompile(`\{([^}/]+)\}`)

type loader struct {
	doc *node
}

func (l *loader) operation(path, method string, r *rawOp) (Operation, error) {
	op := Operation{
		ID:      r.OperationID,
		Method:  strings.ToUpper(method),
		Path:    path,
		Summary: strings.TrimSpace(r.Summary),
	}
	if op.ID == "" {
		return op, fmt.Errorf("missing operationId")
	}
	for _, m := range pathParam.FindAllStringSubmatch(path, -1) {
		op.PathParams = append(op.PathParams, m[1])
	}
	for _, sec := range r.Security {
		names := make([]string, 0, len(sec))
		for k := range sec {
			names = append(names, k)
		}
		sort.Strings(names)
		op.Security = append(op.Security, names...)
	}

	for _, rp := range r.Parameters {
		p, err := l.param(rp)
		if err != nil {
			return op, err
		}
		if p.In != "query" {
			continue
		}
		typ := "string"
		var enum []string
		if p.Schema != nil {
			s, err := l.resolve(p.Schema)
			if err != nil {
				return op, err
			}
			if s.Type != "" {
				typ = s.Type
			}
			for _, e := range s.Enum {
				enum = append(enum, e.Value)
			}
		}
		quals, err := qualifiers(p.Qualifiers)
		if err != nil {
			return op, fmt.Errorf("parameter %s: %w", p.Name, err)
		}
		op.Query = append(op.Query, Param{Name: p.Name, Type: typ, Description: strings.TrimSpace(p.Description),
			Required: p.Required, Enum: enum, Qualifiers: quals})
	}

	if r.RequestBody != nil {
		b, err := l.body(r.RequestBody)
		if err != nil {
			return op, err
		}
		op.Body = b
		if b.FreeformAttributes && contains(op.Security, SignalSignatureSecurity) {
			mt := r.RequestBody.Content["application/json"]
			if mt == nil || mt.Schema == nil {
				return op, fmt.Errorf("signature delivery requires an application/json schema")
			}
			s, err := l.resolve(mt.Schema)
			if err != nil {
				return op, err
			}
			if s.Type != "object" {
				return op, fmt.Errorf("signature delivery requires a JSON object")
			}
			b.SignedJSON = true
		}
	}

	coll, err := l.collection(r.Responses)
	if err != nil {
		return op, err
	}
	op.Collection = coll
	return op, nil
}

func (l *loader) param(p *param) (*param, error) {
	if p.Ref == "" {
		return p, nil
	}
	name, err := refName(p.Ref, "parameters")
	if err != nil {
		return nil, err
	}
	target, ok := l.doc.Components.Parameters[name]
	if !ok || target.Ref != "" {
		return nil, fmt.Errorf("unresolved parameter reference %q", p.Ref)
	}
	return target, nil
}

func (l *loader) body(rb *requestBody) (*Body, error) {
	ct := jsonAPIType
	mt, ok := rb.Content[ct]
	if !ok {
		cts := make([]string, 0, len(rb.Content))
		for k := range rb.Content {
			cts = append(cts, k)
		}
		sort.Strings(cts)
		if len(cts) == 0 {
			return &Body{Required: rb.Required}, nil
		}
		ct = cts[0]
		mt = rb.Content[ct]
	}
	b := &Body{ContentType: ct, Required: rb.Required}
	if mt == nil || mt.Schema == nil {
		return b, nil
	}
	doc, err := l.resolve(mt.Schema)
	if err != nil {
		return nil, err
	}
	if ct == "application/json" && doc.Properties.m["data"] == nil {
		sch, err := l.jsonSchema(doc.raw)
		if err != nil {
			return nil, err
		}
		b.RawJSON = true
		b.Fields = []Field{{Name: "body", Type: "object", Required: rb.Required, Schema: sch, Description: "The documented JSON request object"}}
		return b, nil
	}
	dataRef, ok := doc.Properties.m["data"]
	if !ok {
		if len(doc.Properties.keys) > 0 {
			return nil, fmt.Errorf("request body is not a JSON:API document (no data member)")
		}
		return b, nil
	}
	data, err := l.resolve(dataRef)
	if err != nil {
		return nil, err
	}
	if data.Type == "array" && data.Items != nil {
		// Relationship linkage: data is a list of resource identifiers.
		item, err := l.resolve(data.Items)
		if err != nil {
			return nil, fmt.Errorf("linkage items: %w", err)
		}
		b.Linkage = true
		if t, ok := item.Properties.m["type"]; ok {
			ts, err := l.resolve(t)
			if err != nil {
				return nil, err
			}
			if len(ts.Enum) > 0 {
				b.DataType = ts.Enum[0].Value
			}
		}
		return b, nil
	}
	if t, ok := data.Properties.m["type"]; ok {
		ts, err := l.resolve(t)
		if err != nil {
			return nil, err
		}
		if len(ts.Enum) > 0 {
			b.DataType = ts.Enum[0].Value
		}
	}
	if _, ok := data.Properties.m["id"]; ok {
		b.HasID = true
		b.IDRequired = contains(data.Required, "id")
	}
	if relRef, ok := data.Properties.m["relationships"]; ok {
		rels, err := l.relationships(relRef)
		if err != nil {
			return nil, err
		}
		b.Relationships = rels
	}
	attrRef, ok := data.Properties.m["attributes"]
	if !ok {
		return b, nil
	}
	attrs, err := l.resolve(attrRef)
	if err != nil {
		return nil, err
	}
	if attrs, err = l.mergeAllOf(attrs); err != nil {
		return nil, err
	}
	b.RequiredByCategory = attrs.RequiredByCategory
	if attrs.Type == "object" && len(attrs.Properties.keys) == 0 &&
		(attrs.AdditionalProperties.Kind == yaml.MappingNode || attrs.AdditionalProperties.Value == "true") {
		sch, err := l.jsonSchema(attrs.raw)
		if err != nil {
			return nil, err
		}
		b.FreeformAttributes = true
		b.Fields = []Field{{Name: "body", Type: "object", Required: rb.Required, Schema: sch, Description: attrs.Description}}
		return b, nil
	}
	for _, name := range attrs.Properties.keys {
		fs, err := l.resolve(attrs.Properties.m[name])
		if err != nil {
			return nil, fmt.Errorf("attribute %s: %w", name, err)
		}
		f := Field{
			Name:        name,
			Type:        fs.Type,
			Description: strings.TrimSpace(fs.Description),
			Required:    contains(attrs.Required, name),
		}
		if f.Type == "" {
			f.Type = "value"
			// Infer the input shape of a single object reference while keeping
			// the wrapper's description and full schema for discovery.
			if len(fs.AllOf) == 1 && fs.AllOf[0] != nil && fs.AllOf[0].Ref != "" {
				target, err := l.resolve(fs.AllOf[0])
				if err != nil {
					return nil, fmt.Errorf("attribute %s: %w", name, err)
				}
				if target.Type == "object" {
					f.Type = "object"
				}
			}
		}
		if fs.Default.Kind != 0 {
			if err := fs.Default.Decode(&f.Default); err != nil {
				return nil, fmt.Errorf("attribute %s default: %w", name, err)
			}
			f.HasDefault = true
		}
		for _, e := range fs.Enum {
			f.Enum = append(f.Enum, e.Value)
		}
		if fs.Type == "array" && fs.Items != nil {
			is, err := l.resolve(fs.Items)
			if err != nil {
				return nil, fmt.Errorf("attribute %s items: %w", name, err)
			}
			f.ItemType = is.Type
		}
		if f.Type == "object" || f.Type == "value" || (f.Type == "array" && f.ItemType != "string") {
			sch, err := l.jsonSchema(fs.raw)
			if err != nil {
				return nil, fmt.Errorf("attribute %s schema: %w", name, err)
			}
			f.Schema = sch
		}
		b.Fields = append(b.Fields, f)
	}
	return b, nil
}

// collection reports whether the first 2xx response document has an array in data.
// relationships reads data.relationships of a request body: each member wraps
// a linkage `data` that is a resource identifier, null, or a list of them.
func (l *loader) relationships(ref *schema) ([]Relationship, error) {
	rs, err := l.resolve(ref)
	if err != nil {
		return nil, err
	}
	var out []Relationship
	for _, name := range rs.Properties.keys {
		member, err := l.resolve(rs.Properties.m[name])
		if err != nil {
			return nil, fmt.Errorf("relationship %s: %w", name, err)
		}
		dRef, ok := member.Properties.m["data"]
		if !ok {
			return nil, fmt.Errorf("relationship %s: no data member", name)
		}
		d, err := l.resolve(dRef)
		if err != nil {
			return nil, fmt.Errorf("relationship %s: %w", name, err)
		}
		r := Relationship{Name: name, Required: contains(rs.Required, name), Nullable: d.Nullable}
		ident := d
		if d.Type == "array" && d.Items != nil {
			r.Many = true
			if ident, err = l.resolve(d.Items); err != nil {
				return nil, fmt.Errorf("relationship %s items: %w", name, err)
			}
		}
		t, ok := ident.Properties.m["type"]
		if !ok {
			return nil, fmt.Errorf("relationship %s: linkage has no type", name)
		}
		ts, err := l.resolve(t)
		if err != nil {
			return nil, fmt.Errorf("relationship %s: %w", name, err)
		}
		for _, e := range ts.Enum {
			r.Types = append(r.Types, e.Value)
		}
		if len(r.Types) == 0 {
			return nil, fmt.Errorf("relationship %s: linkage type has no enum", name)
		}
		out = append(out, r)
	}
	return out, nil
}

func (l *loader) collection(resps map[string]*response) (bool, error) {
	codes := make([]string, 0, len(resps))
	for c := range resps {
		if strings.HasPrefix(c, "2") {
			codes = append(codes, c)
		}
	}
	sort.Strings(codes)
	for _, c := range codes {
		for _, mt := range resps[c].Content {
			if mt == nil || mt.Schema == nil {
				continue
			}
			doc, err := l.resolve(mt.Schema)
			if err != nil {
				return false, err
			}
			data, ok := doc.Properties.m["data"]
			if !ok {
				continue
			}
			d, err := l.resolve(data)
			if err != nil {
				return false, err
			}
			return d.Type == "array", nil
		}
	}
	return false, nil
}

// mergeAllOf flattens an object schema composed with allOf (for example a
// shared attribute schema plus extra required members) into one schema whose
// properties and required list are the union of its parts, in contract order.
func (l *loader) mergeAllOf(s *schema) (*schema, error) {
	if len(s.AllOf) == 0 {
		return s, nil
	}
	merged := *s
	merged.AllOf = nil
	merged.Properties = props{m: map[string]*schema{}}
	merged.Required = nil
	own := *s
	own.AllOf = nil
	parts := []*schema{&own}
	for _, p := range s.AllOf {
		r, err := l.resolve(p)
		if err != nil {
			return nil, err
		}
		if r, err = l.mergeAllOf(r); err != nil {
			return nil, err
		}
		parts = append(parts, r)
	}
	for _, r := range parts {
		if r.Type != "" && merged.Type == "" {
			merged.Type = r.Type
		}
		if r.RequiredByCategory != nil && merged.RequiredByCategory == nil {
			merged.RequiredByCategory = r.RequiredByCategory
		}
		for _, k := range r.Properties.keys {
			if _, dup := merged.Properties.m[k]; !dup {
				merged.Properties.keys = append(merged.Properties.keys, k)
			}
			merged.Properties.m[k] = r.Properties.m[k]
		}
		for _, k := range r.Required {
			if !contains(merged.Required, k) {
				merged.Required = append(merged.Required, k)
			}
		}
	}
	return &merged, nil
}

// resolve follows local $ref chains to a concrete schema.
func (l *loader) resolve(s *schema) (*schema, error) {
	seen := map[string]bool{}
	for s.Ref != "" {
		if seen[s.Ref] {
			return nil, fmt.Errorf("cyclic schema reference %q", s.Ref)
		}
		seen[s.Ref] = true
		name, err := refName(s.Ref, "schemas")
		if err != nil {
			return nil, err
		}
		next, ok := l.doc.Components.Schemas[name]
		if !ok || next == nil {
			return nil, fmt.Errorf("unresolved schema reference %q", s.Ref)
		}
		s = next
	}
	return s, nil
}

func refName(ref, kind string) (string, error) {
	prefix := "#/components/" + kind + "/"
	if !strings.HasPrefix(ref, prefix) {
		return "", fmt.Errorf("unsupported reference %q (only local %s are supported)", ref, prefix)
	}
	return strings.TrimPrefix(ref, prefix), nil
}

func contains(ss []string, v string) bool {
	for _, s := range ss {
		if s == v {
			return true
		}
	}
	return false
}
