package rpc

import (
	"encoding/binary"
	"errors"
)

const (
	endpointFragmentMagic   = "MGRF"
	endpointFragmentVersion = byte(1)
	maxFragmentHeaderBytes  = len(endpointFragmentMagic) + 1 + 3*binary.MaxVarintLen64
)

type endpointFragment struct {
	messageID uint64
	total     uint64
	offset    uint64
	data      []byte
}

type endpointAssembly struct {
	messages map[uint64]*endpointMessage
	bytes    int
	limit    int
}

type endpointMessage struct {
	data     []byte
	received int
}

func encodeEndpointFragmentTo(dst []byte, messageID uint64, total, offset int, data []byte, maxFrameBytes int) ([]byte, error) {
	if total <= 0 || offset < 0 || len(data) == 0 || offset > total || len(data) > total-offset || messageID == 0 && (offset != 0 || len(data) != total) {
		return nil, errors.New("invalid rpc fragment")
	}
	var encoder wireEncoder
	if cap(dst) < maxFragmentHeaderBytes+len(data) {
		dst = make([]byte, 0, maxFragmentHeaderBytes+len(data))
	} else {
		dst = dst[:0]
	}
	encoder.data = dst
	encoder.data = append(encoder.data, endpointFragmentMagic...)
	encoder.data = append(encoder.data, endpointFragmentVersion)
	encoder.Uint(messageID)
	encoder.Uint(uint64(total))
	encoder.Uint(uint64(offset))
	encoder.data = append(encoder.data, data...)
	if len(encoder.data) > maxFrameBytes {
		return nil, errors.New("rpc fragment exceeds frame limit")
	}
	return encoder.data, nil
}

func decodeEndpointFragment(payload []byte, limits Limits) (endpointFragment, error) {
	limits = normalizeLimits(limits)
	if len(payload) == 0 || len(payload) > limits.MaxFrameBytes || len(payload) <= len(endpointFragmentMagic)+1 {
		return endpointFragment{}, errors.New("invalid rpc fragment size")
	}
	decoder := newWireDecoder(payload, limits.MaxFrameBytes)
	magic, err := decoder.fixed(len(endpointFragmentMagic))
	if err != nil || string(magic) != endpointFragmentMagic {
		return endpointFragment{}, errors.New("invalid rpc fragment header")
	}
	version, err := decoder.byte()
	if err != nil || version != endpointFragmentVersion {
		return endpointFragment{}, errors.New("invalid rpc fragment header")
	}
	messageID, err := decoder.Uint()
	if err != nil {
		return endpointFragment{}, errors.New("invalid rpc fragment message ID")
	}
	total, err := decoder.Uint()
	if err != nil {
		return endpointFragment{}, errors.New("invalid rpc fragment total")
	}
	fragmentOffset, err := decoder.Uint()
	if err != nil {
		return endpointFragment{}, errors.New("invalid rpc fragment offset")
	}
	chunk, err := decoder.fixed(decoder.Remaining())
	if err != nil {
		return endpointFragment{}, errors.New("invalid rpc fragment data")
	}
	if total == 0 || len(chunk) == 0 || total > uint64(limits.MaxMessageBytes) ||
		total > uint64(limits.MaxInFlightBytes) || fragmentOffset > total || uint64(len(chunk)) > total-fragmentOffset {
		return endpointFragment{}, errors.New("invalid rpc fragment bounds")
	}
	if messageID == 0 && (fragmentOffset != 0 || uint64(len(chunk)) != total) {
		return endpointFragment{}, errors.New("rpc control fragment must be complete")
	}
	return endpointFragment{messageID: messageID, total: total, offset: fragmentOffset, data: chunk}, nil
}

func (assembly *endpointAssembly) append(fragment endpointFragment, previousID *uint64) ([]byte, error) {
	if fragment.messageID == 0 {
		if fragment.offset != 0 || uint64(len(fragment.data)) != fragment.total {
			return nil, errors.New("rpc control fragment must be complete")
		}
		return fragment.data, nil
	}
	message := assembly.messages[fragment.messageID]
	if message == nil {
		if fragment.offset != 0 || fragment.messageID != *previousID+1 {
			return nil, errors.New("rpc fragment sequence is not strictly increasing")
		}
		limit := assembly.limit
		if limit == 0 {
			limit = normalizeLimits(Limits{}).MaxInFlightBytes
		}
		if fragment.total > uint64(limit-assembly.bytes) {
			return nil, errors.New("rpc assembly byte limit exceeded")
		}
		*previousID = fragment.messageID
		// MessageConn.Read transfers the buffer. A complete message needs no assembly copy.
		if uint64(len(fragment.data)) == fragment.total {
			return fragment.data, nil
		}
		if assembly.messages == nil {
			assembly.messages = make(map[uint64]*endpointMessage)
		}
		message = &endpointMessage{data: make([]byte, int(fragment.total))}
		assembly.messages[fragment.messageID] = message
		assembly.bytes += int(fragment.total)
	} else if fragment.total != uint64(len(message.data)) {
		return nil, errors.New("rpc fragment changed an incomplete message")
	}
	if fragment.offset != uint64(message.received) {
		return nil, errors.New("rpc fragment offset is not contiguous")
	}
	copy(message.data[message.received:], fragment.data)
	message.received += len(fragment.data)
	if message.received != len(message.data) {
		return nil, nil
	}
	delete(assembly.messages, fragment.messageID)
	assembly.bytes -= len(message.data)
	return message.data, nil
}
