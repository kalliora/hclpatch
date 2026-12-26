package dsl

import (
	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// Document is the compiled AST of an hclpatch document.
type Document struct {
	Filename string
	Src      []byte

	Meta   Meta
	Params []*Param
	Locals []*Local
	Ops    []Op
}

// Meta holds optional metadata from a `patch { ... }` block.
type Meta struct {
	Name        string
	Description string
	Version     string
	Format      *bool
	Range       hcl.Range
}

// Param represents a `param "<name>" { ... }` declaration.
type Param struct {
	Name        string
	Description string
	Type        cty.Type
	TypeRange   hcl.Range
	HasType     bool
	Default     hcl.Expression // nil if required
	Validations []*Validation
	Range       hcl.Range
}

// Validation represents a `validation { condition = ...; error_message = ... }` block.
type Validation struct {
	Condition    hcl.Expression
	ErrorMessage hcl.Expression
	Range        hcl.Range
}

// Local represents a single attribute inside a `locals { ... }` block.
type Local struct {
	Name  string
	Expr  hcl.Expression
	Range hcl.Range
}

// Op is any executable statement valid at the root body or inside a block body.
type Op interface {
	opNode()
	OpRange() hcl.Range
	OpKind() string
}

// Expect constrains how many blocks a selector must match.
type Expect struct {
	Min   hcl.Expression
	Max   hcl.Expression
	Exact hcl.Expression
	Range hcl.Range
}

// BlockSelector selects child blocks by type and labels (static or dynamic).
type BlockSelector struct {
	// StaticType and StaticLabels come from HCL block header labels.
	// When StaticType == "" and DynamicType != nil, Type/Labels are evaluated dynamically.
	StaticType   string
	StaticLabels []string
	HasStatic    bool

	DynamicType   hcl.Expression
	DynamicLabels hcl.Expression
}

// SelectOp selects matching child blocks and runs nested Ops against each match.
type SelectOp struct {
	Selector BlockSelector
	Where    hcl.Expression
	When     hcl.Expression
	ForEach  hcl.Expression
	Expect   *Expect
	Ops      []Op
	Range    hcl.Range
}

func (*SelectOp) opNode()              {}
func (o *SelectOp) OpRange() hcl.Range { return o.Range }
func (*SelectOp) OpKind() string       { return "select" }

// SetOp creates or updates an attribute.
type SetOp struct {
	StaticName  string
	DynamicName hcl.Expression
	Value       hcl.Expression // Evaluated patch-time expression
	Expr        hcl.Expression // Quasiquoted target HCL expression
	Mode        hcl.Expression // "upsert" (default), "create_only", "update_only"
	Comment     hcl.Expression
	When        hcl.Expression
	ForEach     hcl.Expression
	Range       hcl.Range
}

func (*SetOp) opNode()              {}
func (o *SetOp) OpRange() hcl.Range { return o.Range }
func (*SetOp) OpKind() string       { return "set" }

// RemoveOp deletes an attribute.
type RemoveOp struct {
	StaticName  string
	DynamicName hcl.Expression
	Required    hcl.Expression
	When        hcl.Expression
	ForEach     hcl.Expression
	Range       hcl.Range
}

func (*RemoveOp) opNode()              {}
func (o *RemoveOp) OpRange() hcl.Range { return o.Range }
func (*RemoveOp) OpKind() string       { return "remove" }

// RenameOp renames an attribute key while preserving its value and comments.
type RenameOp struct {
	StaticName  string
	DynamicName hcl.Expression
	To          hcl.Expression
	Required    hcl.Expression
	When        hcl.Expression
	ForEach     hcl.Expression
	Range       hcl.Range
}

func (*RenameOp) opNode()              {}
func (o *RenameOp) OpRange() hcl.Range { return o.Range }
func (*RenameOp) OpKind() string       { return "rename" }

// PatchObjectOp structurally mutates keys inside an HCL object expression.
type PatchObjectOp struct {
	StaticName      string
	DynamicName     hcl.Expression
	CreateIfMissing hcl.Expression
	When            hcl.Expression
	ForEach         hcl.Expression
	Ops             []ObjectSubOp
	Range           hcl.Range
}

func (*PatchObjectOp) opNode()              {}
func (o *PatchObjectOp) OpRange() hcl.Range { return o.Range }
func (*PatchObjectOp) OpKind() string       { return "patch_object" }

// ObjectSubOp is a sub-operation inside `patch_object`.
type ObjectSubOp interface {
	objectSubOp()
	SubOpRange() hcl.Range
}

// ObjectSetOp sets/updates a single key in an object expression.
type ObjectSetOp struct {
	StaticKey  string
	DynamicKey hcl.Expression
	Value      hcl.Expression
	Expr       hcl.Expression
	Mode       hcl.Expression // "upsert" (default), "create_only", "update_only"
	When       hcl.Expression
	ForEach    hcl.Expression
	Range      hcl.Range
}

func (*ObjectSetOp) objectSubOp()            {}
func (o *ObjectSetOp) SubOpRange() hcl.Range { return o.Range }

// ObjectRemoveOp deletes a key from an object expression.
type ObjectRemoveOp struct {
	StaticKey  string
	DynamicKey hcl.Expression
	When       hcl.Expression
	ForEach    hcl.Expression
	Range      hcl.Range
}

func (*ObjectRemoveOp) objectSubOp()            {}
func (o *ObjectRemoveOp) SubOpRange() hcl.Range { return o.Range }

// ObjectRenameOp renames a key inside an object expression.
type ObjectRenameOp struct {
	StaticKey  string
	DynamicKey hcl.Expression
	To         hcl.Expression
	When       hcl.Expression
	ForEach    hcl.Expression
	Range      hcl.Range
}

func (*ObjectRenameOp) objectSubOp()            {}
func (o *ObjectRenameOp) SubOpRange() hcl.Range { return o.Range }

// ObjectMergeOp merges a map/object of evaluated values into an object expression.
type ObjectMergeOp struct {
	Value   hcl.Expression
	Mode    hcl.Expression // "upsert" (default), "create_only", "update_only"
	When    hcl.Expression
	ForEach hcl.Expression
	Range   hcl.Range
}

func (*ObjectMergeOp) objectSubOp()            {}
func (o *ObjectMergeOp) SubOpRange() hcl.Range { return o.Range }

// PatchListOp structurally mutates elements inside an HCL tuple/list expression.
type PatchListOp struct {
	StaticName      string
	DynamicName     hcl.Expression
	CreateIfMissing hcl.Expression
	When            hcl.Expression
	ForEach         hcl.Expression
	Ops             []ListSubOp
	Range           hcl.Range
}

func (*PatchListOp) opNode()              {}
func (o *PatchListOp) OpRange() hcl.Range { return o.Range }
func (*PatchListOp) OpKind() string       { return "patch_list" }

// ListSubOp is a sub-operation inside `patch_list`.
type ListSubOp interface {
	listSubOp()
	SubOpRange() hcl.Range
}

// ListInsertOp appends or prepends an element to a list expression.
type ListInsertOp struct {
	Kind    string // "append" or "prepend"
	Value   hcl.Expression
	Expr    hcl.Expression
	Unique  hcl.Expression
	When    hcl.Expression
	ForEach hcl.Expression
	Range   hcl.Range
}

func (*ListInsertOp) listSubOp()              {}
func (o *ListInsertOp) SubOpRange() hcl.Range { return o.Range }

// ListRemoveOp removes matching element(s) from a list expression.
type ListRemoveOp struct {
	Value   hcl.Expression
	Expr    hcl.Expression
	When    hcl.Expression
	ForEach hcl.Expression
	Range   hcl.Range
}

func (*ListRemoveOp) listSubOp()              {}
func (o *ListRemoveOp) SubOpRange() hcl.Range { return o.Range }

// ListReplaceOp replaces matching element(s) in a list expression.
type ListReplaceOp struct {
	MatchValue hcl.Expression
	MatchExpr  hcl.Expression
	Value      hcl.Expression
	Expr       hcl.Expression
	When       hcl.Expression
	ForEach    hcl.Expression
	Range      hcl.Range
}

func (*ListReplaceOp) listSubOp()              {}
func (o *ListReplaceOp) SubOpRange() hcl.Range { return o.Range }

// BodyTemplate captures a verbatim HCL `body { ... }` block for quasiquote splicing.
type BodyTemplate struct {
	Body       *hclsyntax.Body
	OpenBrace  hcl.Range
	CloseBrace hcl.Range
	Range      hcl.Range
}

// AddBlockOp inserts a new block into the current body.
type AddBlockOp struct {
	Selector BlockSelector
	Position hcl.Expression // "end" (default) or "start"
	Comment  hcl.Expression
	Body     *BodyTemplate
	Ops      []Op
	When     hcl.Expression
	ForEach  hcl.Expression
	Range    hcl.Range
}

func (*AddBlockOp) opNode()              {}
func (o *AddBlockOp) OpRange() hcl.Range { return o.Range }
func (*AddBlockOp) OpKind() string       { return "add_block" }

// EnsureBlockOp finds a matching block (or creates one if absent) and runs nested Ops.
type EnsureBlockOp struct {
	Selector BlockSelector
	Where    hcl.Expression
	Position hcl.Expression // "end" (default) or "start"
	Comment  hcl.Expression
	Body     *BodyTemplate // Applied only when creating the block
	Ops      []Op          // Applied both on create and on existing match
	When     hcl.Expression
	ForEach  hcl.Expression
	Range    hcl.Range
}

func (*EnsureBlockOp) opNode()              {}
func (o *EnsureBlockOp) OpRange() hcl.Range { return o.Range }
func (*EnsureBlockOp) OpKind() string       { return "ensure_block" }

// RemoveBlockOp removes matching child block(s).
type RemoveBlockOp struct {
	Selector BlockSelector
	Where    hcl.Expression
	Expect   *Expect
	When     hcl.Expression
	ForEach  hcl.Expression
	Range    hcl.Range
}

func (*RemoveBlockOp) opNode()              {}
func (o *RemoveBlockOp) OpRange() hcl.Range { return o.Range }
func (*RemoveBlockOp) OpKind() string       { return "remove_block" }

// RenameBlockOp renames block type and/or labels, optionally rewriting references.
type RenameBlockOp struct {
	Selector   BlockSelector
	Where      hcl.Expression
	Expect     *Expect
	ToType     hcl.Expression
	ToLabels   hcl.Expression
	UpdateRefs hcl.Expression
	When       hcl.Expression
	ForEach    hcl.Expression
	Range      hcl.Range
}

func (*RenameBlockOp) opNode()              {}
func (o *RenameBlockOp) OpRange() hcl.Range { return o.Range }
func (*RenameBlockOp) OpKind() string       { return "rename_block" }

// ReplaceRefOp rewrites HCL variable/traversal prefixes across the current body.
type ReplaceRefOp struct {
	From    hcl.Expression // list(string), e.g. ["var", "old_name"]
	To      hcl.Expression // list(string), e.g. ["var", "new_name"]
	When    hcl.Expression
	ForEach hcl.Expression
	Range   hcl.Range
}

func (*ReplaceRefOp) opNode()              {}
func (o *ReplaceRefOp) OpRange() hcl.Range { return o.Range }
func (*ReplaceRefOp) OpKind() string       { return "replace_ref" }

// AssertOp evaluates a condition and fails the patch atomically if false.
type AssertOp struct {
	Condition    hcl.Expression
	ErrorMessage hcl.Expression
	When         hcl.Expression
	ForEach      hcl.Expression
	Range        hcl.Range
}

func (*AssertOp) opNode()              {}
func (o *AssertOp) OpRange() hcl.Range { return o.Range }
func (*AssertOp) OpKind() string       { return "assert" }
