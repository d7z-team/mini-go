package bytecode

// DescriptorTables owns the cold instruction model. Its codecs and dispatch
// are generated from these fields together with the opcode contract.
type DescriptorTables struct {
	Extension     []ExtensionPayload     `json:"extension,omitempty"`
	Local         []LocalPayload         `json:"local,omitempty"`
	Upvalue       []UpvaluePayload       `json:"upvalue,omitempty"`
	Global        []GlobalPayload        `json:"global,omitempty"`
	Address       []AddressPayload       `json:"address,omitempty"`
	Type          []TypePayload          `json:"type,omitempty"`
	Operator      []OperatorPayload      `json:"operator,omitempty"`
	MinMax        []MinMaxPayload        `json:"minmax,omitempty"`
	MakeSequence  []MakeSequencePayload  `json:"makesequence,omitempty"`
	MakeMap       []MakeMapPayload       `json:"makemap,omitempty"`
	MakeStruct    []MakeStructPayload    `json:"makestruct,omitempty"`
	MakeSlice     []MakeSlicePayload     `json:"makeslice,omitempty"`
	MakeWaitable  []MakeWaitablePayload  `json:"makewaitable,omitempty"`
	Select        []SelectPayload        `json:"select,omitempty"`
	Count         []CountPayload         `json:"count,omitempty"`
	Field         []FieldPayload         `json:"field,omitempty"`
	Export        []ExportPayload        `json:"export,omitempty"`
	InitModule    []InitModulePayload    `json:"initmodule,omitempty"`
	Jump          []JumpPayload          `json:"jump,omitempty"`
	Call          []CallPayload          `json:"call,omitempty"`
	CallInterface []CallInterfacePayload `json:"callinterface,omitempty"`
	Closure       []ClosurePayload       `json:"closure,omitempty"`
	Return        []ReturnPayload        `json:"return,omitempty"`
	CallImport    []CallImportPayload    `json:"callimport,omitempty"`
	TypeDispatch  []TypeDispatchPayload  `json:"typedispatch,omitempty"`
	SwitchValue   []SwitchValuePayload   `json:"switchvalue,omitempty"`
	FieldPath     []FieldPathPayload     `json:"fieldpath,omitempty"`
	Reflect       []ReflectPayload       `json:"reflect,omitempty"`
	OpSet         []OpSetPayload         `json:"opset,omitempty"`
}
