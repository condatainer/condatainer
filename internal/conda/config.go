package conda

import (
	"bytes"
	"fmt"
	"os"
	"slices"

	"github.com/condatainer/condatainer/internal/utils"
	"go.yaml.in/yaml/v3"
)

// ParseChannels returns the top-level channels list in priority order. A channels key with nothing below it is an empty list.
func ParseChannels(data []byte) ([]string, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, nil
	}
	doc, err := parseYAMLDocument(data)
	if err != nil {
		return nil, err
	}
	value := mappingValue(doc.Content[0], "channels")
	if value == nil || value.Tag == "!!null" {
		return nil, nil
	}
	if value.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("channels must be a list")
	}
	channels := make([]string, 0, len(value.Content))
	for _, item := range value.Content {
		if item.Kind != yaml.ScalarNode || item.Value == "" {
			return nil, fmt.Errorf("channels holds an entry that is not a name")
		}
		channels = append(channels, item.Value)
	}
	return channels, nil
}

// SetChannels replaces only the top-level channels value, retaining all other
// configuration nodes and comments.
func SetChannels(data []byte, channels []string) ([]byte, error) {
	doc, err := parseYAMLDocument(data)
	if err != nil {
		return nil, err
	}
	root := doc.Content[0]
	value := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	for _, channel := range channels {
		if channel == "" {
			return nil, fmt.Errorf("channel cannot be empty")
		}
		value.Content = append(value.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: channel})
	}

	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == "channels" {
			root.Content[i+1] = value
			return encodeYAML(doc)
		}
	}
	root.Content = append(root.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "channels"}, value)
	return encodeYAML(doc)
}

func ReadChannels(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	channels, err := ParseChannels(data)
	if err != nil {
		return nil, fmt.Errorf("cannot read %s: %w", path, err)
	}
	return channels, nil
}

// WriteChannels saves channels as the channel list of the file at path, and keeps its other settings.
func WriteChannels(path string, channels []string) error {
	return updateChannels(path, func([]string) ([]string, error) { return channels, nil })
}

// updateChannels applies change to the channel list of the file at path.
func updateChannels(path string, change func([]string) ([]string, error)) error {
	return utils.UpdateFile(path, utils.PermFile, func(old []byte) ([]byte, error) {
		channels, err := ParseChannels(old)
		if err != nil {
			return nil, fmt.Errorf("cannot read %s: %w", path, err)
		}
		if channels, err = change(channels); err != nil {
			return nil, err
		}
		updated, err := SetChannels(old, channels)
		if err != nil {
			return nil, fmt.Errorf("cannot change %s: %w", path, err)
		}
		return updated, nil
	})
}

type ChannelChange int

const (
	ChannelAppend ChannelChange = iota
	ChannelPrepend
	ChannelRemove
)

// ChangeChannel updates the saved channel order and reports whether the
// channel was already present.
func (e *Environment) ChangeChannel(channel string, change ChannelChange) (bool, error) {
	if channel == "" {
		return false, fmt.Errorf("channel cannot be empty")
	}
	found := false
	err := updateChannels(e.CondarcPath, func(channels []string) ([]string, error) {
		found = slices.Contains(channels, channel)
		updated := slices.DeleteFunc(slices.Clone(channels), func(c string) bool { return c == channel })
		switch change {
		case ChannelRemove:
			if !found {
				return nil, fmt.Errorf("channel %q is not configured", channel)
			}
			return updated, nil
		case ChannelPrepend:
			return slices.Insert(updated, 0, channel), nil
		case ChannelAppend:
			return append(updated, channel), nil
		}
		return nil, fmt.Errorf("unknown channel change")
	})
	return found && err == nil, err
}

func parseYAMLDocument(data []byte) (*yaml.Node, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}}, nil
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("invalid YAML: %w", err)
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("it is not a list of keys and values")
	}
	return &doc, nil
}

func mappingValue(mapping *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			return mapping.Content[i+1]
		}
	}
	return nil
}

func encodeYAML(doc *yaml.Node) ([]byte, error) {
	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
