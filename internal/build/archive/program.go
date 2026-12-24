package archive

import (
	"bufio"
	"bytes"
	"debug/elf"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/condatainer/condatainer/internal/build/recipe"
	"github.com/condatainer/condatainer/internal/utils"
)

const (
	// headSize is how much of a file is read to tell its kind.
	headSize = 8 << 10
	// maxProgramHead is how far into a program its loader's name is looked for.
	maxProgramHead = 64 << 20
	// maxLoaderName is the longest loader name read, the kernel's own limit on a path.
	maxLoaderName = 4096
)

// kind is the format of a file, told by its first bytes.
type kind int

const (
	kindData kind = iota
	kindText
	kindScript
	kindELF
	kindOtherProgram
)

// program is what the first bytes of one file say.
type program struct {
	kind kind
	arch recipe.Arch
	err  error
}

// check is the reason p cannot run in a Linux root, or nil.
func (p program) check(name string) error {
	if p.err != nil {
		return fmt.Errorf("%s: %w", name, p.err)
	}
	return nil
}

func isScript(head []byte) bool { return bytes.HasPrefix(head, []byte("#!")) }
func isELF(head []byte) bool    { return bytes.HasPrefix(head, []byte(elf.ELFMAG)) }

// isOtherProgram reports whether head opens a macOS or a Windows program.
func isOtherProgram(head []byte) bool {
	for _, magic := range []string{"\xcf\xfa\xed\xfe", "\xce\xfa\xed\xfe", "\xca\xfe\xba\xbe", "MZ"} {
		if bytes.HasPrefix(head, []byte(magic)) {
			return true
		}
	}
	return false
}

// readProgram tells the kind of the file r is at the start of, and for an ELF one its CPU and its loader.
func readProgram(r *bufio.Reader) (program, error) {
	head, err := r.Peek(headSize)
	if err != nil && !errors.Is(err, io.EOF) {
		return program{}, err
	}
	switch {
	case isELF(head):
		return readELF(r)
	case isScript(head):
		return program{kind: kindScript}, nil
	case isOtherProgram(head):
		return program{kind: kindOtherProgram, err: utils.Refuse(ErrSystem, "it is a macOS or Windows program")}, nil
	case bytes.IndexByte(head, 0) < 0:
		return program{kind: kindText}, nil
	}
	return program{kind: kindData}, nil
}

// headReader serves the start of a stream by offset, and reads on only when asked for bytes it does not hold yet.
type headReader struct {
	r   io.Reader
	buf bytes.Buffer
}

// at returns size bytes from off. A nil slice with no error is a range outside the file or past maxProgramHead.
func (h *headReader) at(off, size uint64) ([]byte, error) {
	if off > maxProgramHead || size > maxProgramHead-off {
		return nil, nil
	}
	if missing := int64(off+size) - int64(h.buf.Len()); missing > 0 {
		if _, err := io.CopyN(&h.buf, h.r, missing); err != nil {
			if !errors.Is(err, io.EOF) {
				return nil, err
			}
			return nil, nil
		}
	}
	return h.buf.Bytes()[off : off+size], nil
}

// readELF reads the CPU, the system and the loader of an ELF file. A damaged header is a problem of the program, and only a failed read is an error.
func readELF(r io.Reader) (program, error) {
	p := program{kind: kindELF}
	damaged := func() (program, error) {
		p.err = utils.Refuse(ErrNotApp, "its ELF header cannot be read")
		return p, nil
	}
	h := &headReader{r: r}
	ident, err := h.at(0, 20)
	if err != nil {
		return p, err
	}
	if ident == nil {
		return damaged()
	}
	if abi := elf.OSABI(ident[elf.EI_OSABI]); abi != elf.ELFOSABI_NONE && abi != elf.ELFOSABI_LINUX {
		p.err = utils.Refuse(ErrSystem, "it is a program for %s", strings.TrimPrefix(abi.String(), "ELFOSABI_"))
		return p, nil
	}
	little := elf.Data(ident[elf.EI_DATA]) == elf.ELFDATA2LSB
	order := binary.ByteOrder(binary.BigEndian)
	if little {
		order = binary.LittleEndian
	}
	machine := elf.Machine(order.Uint16(ident[18:]))
	switch wide := elf.Class(ident[elf.EI_CLASS]) == elf.ELFCLASS64; {
	case wide && little && machine == elf.EM_X86_64:
		p.arch = recipe.ArchAMD64
	case wide && little && machine == elf.EM_AARCH64:
		p.arch = recipe.ArchARM64
	default:
		p.err = utils.Refuse(ErrCPU, "it is a program for %s", strings.TrimPrefix(machine.String(), "EM_"))
		return p, nil
	}
	if bytes.Equal(ident[8:11], []byte("AI\x02")) {
		p.err = utils.Refuse(ErrType, "it is an AppImage, which is not supported")
		return p, nil
	}

	raw, err := h.at(0, uint64(binary.Size(elf.Header64{})))
	if err != nil {
		return p, err
	}
	if raw == nil {
		return damaged()
	}
	var header elf.Header64
	if err := binary.Read(bytes.NewReader(raw), order, &header); err != nil {
		return damaged()
	}
	size := uint64(binary.Size(elf.Prog64{}))
	if header.Phnum > 0 && uint64(header.Phentsize) != size {
		return damaged()
	}
	if raw, err = h.at(header.Phoff, uint64(header.Phnum)*size); err != nil {
		return p, err
	}
	if raw == nil {
		return damaged()
	}
	segments := make([]elf.Prog64, header.Phnum)
	if err := binary.Read(bytes.NewReader(raw), order, segments); err != nil {
		return damaged()
	}
	for _, s := range segments {
		if elf.ProgType(s.Type) != elf.PT_INTERP {
			continue
		}
		if s.Filesz > maxLoaderName {
			return damaged()
		}
		name, err := h.at(s.Off, s.Filesz)
		if err != nil {
			return p, err
		}
		if name == nil {
			return damaged()
		}
		if loader := string(bytes.TrimRight(name, "\x00")); strings.HasPrefix(loader, "/lib/ld-musl-") {
			p.err = utils.Refuse(ErrMusl, "it needs the musl C library (%s), which the container does not have", loader)
		}
	}
	return p, nil
}
