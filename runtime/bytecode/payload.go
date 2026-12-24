package bytecode

import "github.com/d7z-team/mini-go/compiler/types"

type ExtensionPayload struct {
	Index uint32 `json:"index"`
}

type InstructionContract struct {
	Key         string             `json:"key"`
	Fingerprint string             `json:"fingerprint"`
	Cost        uint32             `json:"cost"`
	Snapshot    bool               `json:"snapshot,omitempty"`
	Inputs      []InstructionInput `json:"inputs,omitempty"`
	Outputs     []types.TypeRef    `json:"outputs,omitempty"`
}

type InstructionInput struct {
	Type      types.TypeRef      `json:"type"`
	Limit     uint32             `json:"limit,omitempty"`
	Immediate bool               `json:"immediate,omitempty"`
	Write     bool               `json:"write,omitempty"`
	Fields    []InstructionField `json:"fields,omitempty"`
}

type InstructionField struct {
	Path  []uint32 `json:"path"`
	Write bool     `json:"write,omitempty"`
}

type OpSetPayload struct {
	Ops []string `json:"ops"`
}

type LocalPayload struct {
	Local  string `json:"local"`
	Rebind bool   `json:"rebind,omitempty"`
}

type UpvaluePayload struct {
	Upvalue string `json:"upvalue"`
}

type GlobalPayload struct {
	Global string `json:"global"`
}

type AddressPayload struct {
	ModulePath string               `json:"module_path,omitempty"`
	Export     string               `json:"export,omitempty"`
	Kind       string               `json:"kind"`
	Local      string               `json:"local,omitempty"`
	Upvalue    string               `json:"upvalue,omitempty"`
	Global     string               `json:"global,omitempty"`
	Path       []AddressPathSegment `json:"path,omitempty"`
}

type AddressPathSegment struct {
	Kind  string `json:"kind"`
	Field string `json:"field,omitempty"`
	Local string `json:"local,omitempty"`
}

type TypePayload struct {
	Type types.TypeRef `json:"type"`
}

type TypeDispatchPayload struct {
	Subject       string     `json:"subject"`
	DefaultTarget uint32     `json:"default"`
	DefaultLocal  string     `json:"default_local,omitempty"`
	Cases         []TypeCase `json:"cases"`
}

type TypeCase struct {
	Type     types.TypeRef `json:"type"`
	Target   uint32        `json:"target"`
	Binding  string        `json:"binding,omitempty"`
	Original bool          `json:"original,omitempty"`
}

type OperatorPayload struct {
	Operator string `json:"operator"`
}

type MinMaxPayload struct {
	Type     types.TypeRef `json:"type"`
	Operator string        `json:"operator"`
	ArgCount int           `json:"arg_count"`
}

type MakeSequencePayload struct {
	Type         types.TypeRef `json:"type"`
	ElementCount int           `json:"element_count"`
}

type MakeMapPayload struct {
	Type        types.TypeRef `json:"type"`
	EntryCount  int           `json:"entry_count"`
	HasCapacity bool          `json:"has_capacity,omitempty"`
}

type MakeStructPayload struct {
	Type   types.TypeRef `json:"type"`
	Fields []string      `json:"fields,omitempty"`
}

type MakeSlicePayload struct {
	Type        types.TypeRef `json:"type"`
	HasCapacity bool          `json:"has_capacity,omitempty"`
}

type MakeWaitablePayload struct {
	Type types.TypeRef `json:"type"`
}

// SelectPayload commits one communication and stores its index and receive
// results in locals. A default selection stores index -1.
type SelectPayload struct {
	Index   string       `json:"index"`
	Default bool         `json:"default,omitempty"`
	Cases   []SelectCase `json:"cases,omitempty"`
}

type SelectCase struct {
	Channel string `json:"channel"`
	Send    string `json:"send,omitempty"`
	Value   string `json:"value,omitempty"`
	OK      string `json:"ok,omitempty"`
}

type CountPayload struct {
	Count  int  `json:"count"`
	Expand bool `json:"expand,omitempty"`
}

type FieldPayload struct {
	Field string `json:"field"`
}

// ReflectOp selects a statically typed operation in the reflection contract.
type ReflectOp uint16

type ReflectPayload struct {
	Op ReflectOp `json:"op"`
}

// FieldPathPayload identifies fields by their declaration indexes. A path has
// at most 16 segments so one dispatch always performs bounded work.
type FieldPathPayload struct {
	Type   types.TypeRef `json:"type"`
	Fields []uint32      `json:"fields"`
}

type ExportPayload struct {
	ModulePath string `json:"module_path"`
	Export     string `json:"export"`
}

type InitModulePayload struct {
	ModulePath string `json:"module_path"`
}

type JumpPayload struct {
	Target uint32 `json:"target"`
	Negate bool   `json:"negate,omitempty"`
}

// SwitchValuePayload preserves a constant switch and its executable targets.
type SwitchValuePayload struct {
	Type    types.TypeRef `json:"type"`
	Default uint32        `json:"default"`
	Cases   []ValueCase   `json:"cases"`
}

type ValueCase struct {
	Constant string `json:"constant"`
	Target   uint32 `json:"target"`
}

type CallPayload struct {
	ModulePath  string `json:"module_path,omitempty"`
	Function    string `json:"function,omitempty"`
	ArgCount    int    `json:"arg_count"`
	ResultCount int    `json:"result_count,omitempty"`
}

type CallInterfacePayload struct {
	InterfaceType types.TypeRef `json:"interface_type"`
	Method        string        `json:"method"`
	ArgCount      int           `json:"arg_count"`
	ResultCount   int           `json:"result_count,omitempty"`
}

type ClosurePayload struct {
	ModulePath string           `json:"module_path,omitempty"`
	Function   string           `json:"function"`
	Captures   []AddressPayload `json:"captures,omitempty"`
}

type ReturnPayload struct {
	ResultCount int `json:"result_count"`
}

// CallImportPayload is the revision-local import slot resolved during preparation.
type CallImportPayload struct {
	Route        string      `json:"route,omitempty"`
	ContractHash string      `json:"contract_hash,omitempty"`
	ReceiverHash string      `json:"receiver_hash,omitempty"`
	Ownership    string      `json:"ownership,omitempty"`
	Name         IntrinsicID `json:"name"`
	Signature    string      `json:"signature"`
}
