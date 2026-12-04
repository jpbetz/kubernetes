/*
Copyright 2026 The Kubernetes Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package generators

import (
	"fmt"
	"io"
	"slices"
	"sort"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/code-generator/cmd/validation-gen/util"
	"k8s.io/code-generator/cmd/validation-gen/validators"
	"k8s.io/gengo/v2/generator"
	"k8s.io/gengo/v2/types"
	"k8s.io/klog/v2"
)

// genFeatureGate generates the runtime support for +k8s:dropField into a
// per-package file, registered into the scheme. For each droppable field, the
// generated code checks the gating option conditions on op (e.g.
// !op.HasOption("MyGate") from +k8s:ifDisabled(MyGate)=+k8s:dropField) and
// wipes the field unless it was already set in oldObj. Generated code
// references option names as strings only -- the apiserver decides whether a
// gate is enabled -- so it has no feature-package dependency.
type genFeatureGate struct {
	genBase
	optionsCache map[*typeNode]sets.Set[string]
}

func NewGenFeatureGate(outputFilename, outputPackage string, rootTypes []*types.Type, discovered *typeDiscoverer, schemeRegistry types.Name) *genFeatureGate {
	return &genFeatureGate{
		genBase:      newGenBase(outputFilename, outputPackage, rootTypes, discovered, schemeRegistry),
		optionsCache: map[*typeNode]sets.Set[string]{},
	}
}

// hasFeatureGates reports whether any root type has a +k8s:dropField field, so
// targets can skip attaching the generator for packages with none.
func (g *genFeatureGate) hasFeatureGates() bool {
	for _, rt := range g.rootTypes {
		if tn := g.discovered.typeNodes[rt]; tn != nil && g.optionsForNode(tn).Len() > 0 {
			return true
		}
	}
	return false
}

// Init emits RegisterDropFields, which registers each root's option names and
// drop function into the scheme.
func (g *genFeatureGate) Init(c *generator.Context, w io.Writer) error {
	sw := generator.NewSnippetWriter(w, c, "$", "$")

	var roots []*typeNode
	for _, rt := range g.rootTypes {
		if tn := g.discovered.typeNodes[rt]; tn != nil && g.optionsForNode(tn).Len() > 0 {
			roots = append(roots, tn)
		}
	}
	if len(roots) == 0 {
		return sw.Error()
	}

	scheme := c.Universe.Type(g.schemeRegistry)
	schemePtr := &types.Type{Kind: types.Pointer, Elem: scheme}
	opType := c.Universe.Type(types.Name{Package: "k8s.io/apimachinery/pkg/api/operation", Name: "Operation"})
	safeCast := c.Universe.Function(types.Name{Package: "k8s.io/apimachinery/pkg/api/safe", Name: "Cast"})

	sw.Do("func init() { localSchemeBuilder.Register(RegisterDropFields) }\n\n", nil)
	sw.Do("// RegisterDropFields adds declarative field-dropping support to the scheme.\n", nil)
	sw.Do("func RegisterDropFields(scheme $.scheme|raw$) error {\n", generator.Args{"scheme": schemePtr})
	for _, tn := range roots {
		t := tn.valueType
		specFields, statusFields := partitionRootFields(tn)
		hasSpec := g.optionsViaFields(specFields).Len() > 0
		hasStatus := g.optionsViaFields(statusFields).Len() > 0
		gates := sortedList(g.optionsForNode(tn))

		targs := generator.Args{
			"t":        t,
			"name":     t.Name.Name,
			"op":       opType,
			"safeCast": safeCast,
			"gates":    quotedList(gates),
		}

		sw.Do("scheme.AddDropFieldFuncs(\n", nil)
		sw.Do("(*$.t|raw$)(nil),\n", targs)
		sw.Do("[]string{$.gates$},\n", targs)
		sw.Do("func(op $.op|raw$, object, oldObject interface{}) {\n", targs)
		sw.Do("obj := object.(*$.t|raw$)\n", targs)
		sw.Do("oldObj := $.safeCast|raw$[*$.t|raw$](oldObject)\n", targs)
		sw.Do("switch op.Request.SubresourcePath() {\n", nil)
		if hasSpec {
			sw.Do("case \"/\":\nDropDisabledFields_$.name$(op, obj, oldObj)\n", targs)
		}
		if hasStatus {
			sw.Do("case \"/status\":\nDropDisabledStatusFields_$.name$(op, obj, oldObj)\n", targs)
		}
		sw.Do("}\n},\n", nil)
		sw.Do(")\n", nil)
	}
	sw.Do("return nil\n}\n\n", nil)
	sw.Do("func dropOptionMatches(op $.op|raw$, option string, wantEnabled bool) bool {\n", generator.Args{"op": opType})
	sw.Do("on, defined := op.HasOption(option)\n", nil)
	sw.Do("return defined && on == wantEnabled\n", nil)
	sw.Do("}\n\n", nil)
	return sw.Error()
}

func (g *genFeatureGate) Filter(_ *generator.Context, t *types.Type) bool {
	tn := g.discovered.typeNodes[t]
	return tn != nil && tn.valueType.Kind == types.Struct && g.optionsForNode(tn).Len() > 0
}

func (g *genFeatureGate) GenerateType(c *generator.Context, t *types.Type, w io.Writer) error {
	sw := generator.NewSnippetWriter(w, c, "$", "$")
	tn := g.discovered.typeNodes[t]
	opType := c.Universe.Type(types.Name{Package: "k8s.io/apimachinery/pkg/api/operation", Name: "Operation"})

	if slices.Contains(g.rootTypes, t) {
		specFields, statusFields := partitionRootFields(tn)
		if g.optionsViaFields(specFields).Len() > 0 {
			g.emitDropFunc(tn, "DropDisabledFields_"+t.Name.Name, specFields, opType, sw)
		}
		if g.optionsViaFields(statusFields).Len() > 0 {
			g.emitDropFunc(tn, "DropDisabledStatusFields_"+t.Name.Name, statusFields, opType, sw)
		}
		return sw.Error()
	}

	g.emitDropFunc(tn, "dropDisabledFields_"+t.Name.Name, tn.fields, opType, sw)
	return sw.Error()
}

func (g *genFeatureGate) emitDropFunc(tn *typeNode, funcName string, fields []*childNode, opType *types.Type, sw *generator.SnippetWriter) {
	t := tn.valueType
	sw.Do("func $.fn$(op $.op|raw$, obj, oldObj *$.t|raw$) {\n", generator.Args{"fn": funcName, "op": opType, "t": t})
	sw.Do("if obj == nil {\nreturn\n}\n", nil)
	for _, ch := range fields {
		if len(ch.fieldValidations.DropFieldRules) > 0 {
			g.emitDropLeaf(t, ch, sw)
			continue
		}
		if ch.node != nil && g.optionsForNode(ch.node).Len() > 0 {
			g.emitRecurseDrop(t, ch, sw)
		}
	}
	sw.Do("}\n\n", nil)
}

func (g *genFeatureGate) emitDropLeaf(t *types.Type, ch *childNode, sw *generator.SnippetWriter) {
	cond := dropRulesConditionExpr(ch.fieldValidations.DropFieldRules)
	nt := util.NativeType(ch.childType)
	switch nt.Kind {
	case types.Pointer:
		sw.Do("if ($.cond$) && (oldObj == nil || oldObj.$.f$ == nil) {\nobj.$.f$ = nil\n}\n",
			generator.Args{"cond": cond, "f": ch.name})
	case types.Slice, types.Map:
		sw.Do("if ($.cond$) && (oldObj == nil || len(oldObj.$.f$) == 0) {\nobj.$.f$ = nil\n}\n",
			generator.Args{"cond": cond, "f": ch.name})
	case types.Builtin:
		if nt.Name.Name == "bool" {
			sw.Do("if ($.cond$) && (oldObj == nil || !oldObj.$.f$) {\nobj.$.f$ = false\n}\n",
				generator.Args{"cond": cond, "f": ch.name})
		} else {
			sw.Do("if ($.cond$) && (oldObj == nil || oldObj.$.f$ == $.zero$) {\nobj.$.f$ = $.zero$\n}\n",
				generator.Args{"cond": cond, "f": ch.name, "zero": builtinZeroLiteral(nt)})
		}
	default:
		klog.Fatalf("dropfield-gen: %s.%s: dropField is not supported on fields of kind %s (supported: pointer/slice/map/builtin)", t.Name.Name, ch.name, ch.childType.Kind)
	}
}

func (g *genFeatureGate) emitRecurseDrop(t *types.Type, ch *childNode, sw *generator.SnippetWriter) {
	nt := util.NativeType(ch.childType)
	switch nt.Kind {
	case types.Struct:
		elem := ch.node.valueType
		sw.Do("{\nvar oldField *$.elem|raw$\nif oldObj != nil {\noldField = &oldObj.$.f$\n}\ndropDisabledFields_$.name$(op, &obj.$.f$, oldField)\n}\n",
			generator.Args{"elem": elem, "name": elem.Name.Name, "f": ch.name})
	case types.Pointer:
		elem := ch.node.valueType
		sw.Do("if obj.$.f$ != nil {\nvar oldField *$.elem|raw$\nif oldObj != nil {\noldField = oldObj.$.f$\n}\ndropDisabledFields_$.name$(op, obj.$.f$, oldField)\n}\n",
			generator.Args{"elem": elem, "name": elem.Name.Name, "f": ch.name})
	case types.Slice:
		elemNode := ch.node.resolveElemNode()
		if elemNode == nil {
			klog.Fatalf("dropfield-gen: %s.%s: cannot resolve slice element type", t.Name.Name, ch.name)
		}
		elem := elemNode.valueType
		if util.NativeType(nt.Elem).Kind == types.Pointer {
			sw.Do("for i := range obj.$.f$ {\nif obj.$.f$[i] != nil {\nvar oldElem *$.elem|raw$\nif oldObj != nil && i < len(oldObj.$.f$) {\noldElem = oldObj.$.f$[i]\n}\ndropDisabledFields_$.name$(op, obj.$.f$[i], oldElem)\n}\n}\n",
				generator.Args{"elem": elem, "name": elem.Name.Name, "f": ch.name})
		} else {
			sw.Do("for i := range obj.$.f$ {\nvar oldElem *$.elem|raw$\nif oldObj != nil && i < len(oldObj.$.f$) {\noldElem = &oldObj.$.f$[i]\n}\ndropDisabledFields_$.name$(op, &obj.$.f$[i], oldElem)\n}\n",
				generator.Args{"elem": elem, "name": elem.Name.Name, "f": ch.name})
		}
	case types.Map:
		elemNode := ch.node.resolveElemNode()
		if elemNode == nil {
			klog.Fatalf("dropfield-gen: %s.%s: cannot resolve map value type", t.Name.Name, ch.name)
		}
		elem := elemNode.valueType
		if util.NativeType(nt.Elem).Kind == types.Pointer {
			sw.Do("for k, v := range obj.$.f$ {\nif v != nil {\nvar oldElem *$.elem|raw$\nif oldObj != nil {\noldElem = oldObj.$.f$[k]\n}\ndropDisabledFields_$.name$(op, v, oldElem)\n}\n}\n",
				generator.Args{"elem": elem, "name": elem.Name.Name, "f": ch.name})
		} else {
			sw.Do("for k, v := range obj.$.f$ {\nvar oldElem *$.elem|raw$\nif oldObj != nil {\nif ov, ok := oldObj.$.f$[k]; ok {\noldElem = &ov\n}\n}\ndropDisabledFields_$.name$(op, &v, oldElem)\nobj.$.f$[k] = v\n}\n",
				generator.Args{"elem": elem, "name": elem.Name.Name, "f": ch.name})
		}
	default:
		klog.Fatalf("dropfield-gen: %s.%s: cannot recurse into %s", t.Name.Name, ch.name, ch.childType.Kind)
	}
}

func dropRulesConditionExpr(rules []validators.DropFieldRule) string {
	ruleExprs := make([]string, 0, len(rules))
	for _, r := range rules {
		parts := make([]string, 0, len(r.Options))
		for _, opt := range r.Options {
			parts = append(parts, fmt.Sprintf("dropOptionMatches(op, %s, %t)", strconv.Quote(opt.Option), opt.Enabled))
		}
		expr := strings.Join(parts, " && ")
		if len(rules) > 1 && len(parts) > 1 {
			expr = "(" + expr + ")"
		}
		ruleExprs = append(ruleExprs, expr)
	}
	return strings.Join(ruleExprs, " || ")
}

// partitionRootFields splits a root type's fields into spec scope (everything
// except the field named Status) and status scope.
func partitionRootFields(tn *typeNode) (spec, status []*childNode) {
	for _, ch := range tn.fields {
		if ch.name == "Status" {
			status = append(status, ch)
		} else {
			spec = append(spec, ch)
		}
	}
	return spec, status
}

func (g *genFeatureGate) optionsViaFields(fields []*childNode) sets.Set[string] {
	result := sets.New[string]()
	for _, ch := range fields {
		for _, r := range ch.fieldValidations.DropFieldRules {
			for _, opt := range r.Options {
				result.Insert(opt.Option)
			}
		}
		if ch.node != nil {
			result.Insert(g.optionsForNode(ch.node).UnsortedList()...)
		}
	}
	return result
}

// optionsForNode returns the option names reachable from tn, walking the
// discovered graph (alias-safe, cycle-safe).
func (g *genFeatureGate) optionsForNode(tn *typeNode) sets.Set[string] {
	return g.optionsForNodeRec(tn, map[*typeNode]bool{})
}

func (g *genFeatureGate) optionsForNodeRec(tn *typeNode, stack map[*typeNode]bool) sets.Set[string] {
	if tn == nil {
		return sets.New[string]()
	}
	if cached, ok := g.optionsCache[tn]; ok {
		return cached
	}
	if stack[tn] {
		return sets.New[string]() // cycle: don't cache the partial result
	}
	stack[tn] = true
	defer delete(stack, tn)

	result := sets.New[string]()
	switch tn.valueType.Kind {
	case types.Struct:
		for _, ch := range tn.fields {
			for _, r := range ch.fieldValidations.DropFieldRules {
				for _, opt := range r.Options {
					result.Insert(opt.Option)
				}
			}
			result.Insert(g.optionsForNodeRec(ch.node, stack).UnsortedList()...)
		}
	case types.Slice:
		result.Insert(g.optionsForNodeRec(tn.resolveElemNode(), stack).UnsortedList()...)
	case types.Map:
		result.Insert(g.optionsForNodeRec(tn.resolveElemNode(), stack).UnsortedList()...)
		result.Insert(g.optionsForNodeRec(tn.resolveKeyNode(), stack).UnsortedList()...)
	case types.Alias:
		if tn.underlying != nil {
			result.Insert(g.optionsForNodeRec(tn.underlying.node, stack).UnsortedList()...)
		}
	}
	g.optionsCache[tn] = result
	return result
}

func quotedList(items []string) string {
	quoted := make([]string, len(items))
	for i, item := range items {
		quoted[i] = strconv.Quote(item)
	}
	return strings.Join(quoted, ", ")
}

func builtinZeroLiteral(nt *types.Type) string {
	switch nt.Name.Name {
	case "bool":
		return "false"
	case "string":
		return `""`
	default:
		// All numeric builtins (int*, uint*, float*, byte, rune).
		return "0"
	}
}

func sortedList(s sets.Set[string]) []string {
	out := s.UnsortedList()
	sort.Strings(out)
	return out
}
