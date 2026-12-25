package minigo

//go:generate go run ./cmd/mini-go-dev unicode
//go:generate go run ./cmd/mini-go-dev compiler-binary
//go:generate go run ./cmd/mini-go-dev bytecode-json
//go:generate go run ./cmd/mini-go-dev bytecode-binary
//go:generate go run ./cmd/mini-go-dev inline-binary

//go:generate go run ./cmd/mini-go asm generate -runtime -go-out runtime/standard_generated.go -rust-out playground/runtime-rust/src/standard_generated.rs -ts-out playground/runtime-typescript/src/vm/standard.generated.ts vm/asm/ops
//go:generate go run ./cmd/mini-go -C testdata/asm/source asm generate -module example.org/fast -go-out ../generated/ops.go -go-package generated -rust-out ../generated/ops.rs -ts-out ../generated/ops.ts ./ops

//go:generate go run ./cmd/mini-go-dev rpc-protocol
//go:generate go run ./cmd/mini-go rpc generate -go-out testdata/rpc/generated/go/types/binding.go -rust-out testdata/rpc/generated/rust/types.rs -mgo-out testdata/rpc/generated/mgo/types/binding.mgo -ts-out testdata/rpc/generated/typescript/types.ts testdata/rpc/schema/types.mrpc
//go:generate go run ./cmd/mini-go rpc generate -go-out testdata/rpc/generated/go/service/binding.go -rust-out testdata/rpc/generated/rust/service.rs -mgo-out testdata/rpc/generated/mgo/service/binding.mgo -ts-out testdata/rpc/generated/typescript/service.ts testdata/rpc/schema/service.mrpc

//go:generate go run ./cmd/mini-go-dev vscode-grammar -out-dir vscode-ext/syntaxes

//go:generate go run ./cmd/mini-go rpc generate -go-out stdlib/host/clock/binding_gen.go -rust-out playground/runtime-rust/src/stdlib_host/clock_generated.rs -ts-out playground/runtime-typescript/src/runtime/clock.generated.ts stdlib/host/clock/clock.mrpc
//go:generate go run ./cmd/mini-go rpc generate -mgo-out stdlib/src/goimpl/process/process_mrpc_gen.mgo -go-out stdlib/host/exec/binding_gen.go stdlib/host/exec/process.mrpc
//go:generate go run ./cmd/mini-go rpc generate -mgo-out stdlib/src/goimpl/stdio/console_mrpc_gen.mgo -go-out stdlib/host/console/binding_gen.go -rust-out playground/runtime-rust/src/stdlib_host/console_generated.rs stdlib/host/console/console.mrpc
//go:generate go run ./cmd/mini-go rpc generate -mgo-out stdlib/src/os/os_mrpc_gen.mgo -go-out stdlib/host/os/binding_gen.go -rust-out playground/runtime-rust/src/stdlib_host/os_generated.rs stdlib/host/os/types.mrpc stdlib/host/os/filesystem.mrpc stdlib/host/os/environment.mrpc
//go:generate go run ./cmd/mini-go rpc generate -go-out rpc/gateway/control_mrpc_gen.go -rust-out playground/runtime-rust/src/rpc/control_generated.rs rpc/gateway/control.mrpc
//go:generate go run ./cmd/mini-go-dev compiler-identity -out runtime/bytecode/identity.go

//go:generate -command asm-image go run ./cmd/mini-go -C testdata/asm/source build -module example.org/fast -code-mode reloadable -entry main=Main -entry mixed=Mixed -entry references=References -entry relay=Relay -entry available=Available -entry values=Values -entry windows=Windows -entry large=Large -entry aliased=Aliased -entry shared=Shared -entry sum=Sum -entry find=Find -entry move=Move
//go:generate asm-image -O 0 -o ../o0.json .
//go:generate asm-image -O 1 -o ../o1.json .
//go:generate asm-image -O 2 -o ../o2.json .

//go:generate go run ./cmd/mini-go-dev rpc-fixtures -root testdata/rpc
//go:generate go run ./cmd/mini-go-dev rpc-fixtures -root testdata/stdlib-host
//go:generate go run ./cmd/mini-go-dev contract-spec -out spec/bytecode.json

//go:generate go run ./cmd/mini-go-dev runtime-contract -out playground/runtime-rust/src/contract_generated.rs -typescript-out playground/runtime-typescript/src/vm/contract.generated.ts -vectors testdata/runtime/wire.json

//go:generate go run ./cmd/mini-go-dev runtime-vectors -out testdata/runtime/execution.json.gz

//go:generate go run ./cmd/mini-go-dev runtime-state-vectors -out testdata/runtime/state.json testdata/runtime/memory_entry.json testdata/runtime/memory_slice.json testdata/runtime/memory_channel.json testdata/runtime/memory_pointer.json testdata/runtime/memory_pointer_view.json testdata/runtime/memory_frame.json testdata/runtime/memory_zero_array.json testdata/runtime/memory_call.json testdata/runtime/memory_tail_call.json testdata/runtime/memory_initialization.json testdata/runtime/memory_root_initialization.json testdata/runtime/memory_export_initialization.json

//go:generate go run ./cmd/mini-go-dev runtime-stdlib-vectors -out testdata/runtime/stdlib.json.gz
//go:generate go run ./cmd/mini-go-dev runtime-manifest -root testdata/runtime

//go:generate go run ./cmd/mini-go -C playground/runtime-rust/examples/blocks/arithmetic build -module examples/arithmetic -O 2 -entry default=Main -o ../arithmetic.json .
//go:generate go run ./cmd/mini-go -C playground/runtime-rust/examples/blocks/closure build -module examples/closure -O 2 -entry default=Main -o ../closure.json .
//go:generate go run ./cmd/mini-go -C playground/runtime-rust/examples/blocks/stateful build -module examples/stateful -O 2 -entry default=Main -o ../stateful.json .

//go:generate go run ./cmd/mini-go -C testdata/debug/source build -O 2 -code-mode reloadable -module sample -entry default=Answer -o ../image.json -symbols-out ../symbols.json -sources-out ../sources.json
//go:generate go run ./cmd/mini-go -C testdata/debug/source build -O 2 -code-mode reloadable -module sample -entry default=Replacement -o ../replacement.json
