package main

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
	"golang.org/x/net/html"
)

type markdownDestination struct {
	value   string
	isImage bool
}

var markdownParser = goldmark.New().Parser()

// markdownIssues describes each link and image in a Markdown file or template that points at the wrong place. A
// template's links resolve from the files it generates, so only a Markdown file's have to exist.
func markdownIssues(root, path string, contents []byte) []string {
	ext := filepath.Ext(path)
	if ext != ".md" && ext != ".tmpl" {
		return nil
	}
	document := markdownParser.Parse(text.NewReader(contents))
	var destinations []markdownDestination
	if err := ast.Walk(document, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node := node.(type) {
		case *ast.Link:
			destinations = append(destinations, markdownDestination{value: string(node.Destination)})
		case *ast.Image:
			destinations = append(destinations, markdownDestination{value: string(node.Destination), isImage: true})
		case *ast.RawHTML:
			htmlDestinations, err := rawHTMLDestinations(node.Segments.Value(contents))
			if err != nil {
				return ast.WalkStop, err
			}
			destinations = append(destinations, htmlDestinations...)
		case *ast.HTMLBlock:
			htmlContents := node.Lines().Value(contents)
			if node.HasClosure() {
				htmlContents = append(htmlContents, node.ClosureLine.Value(contents)...)
			}
			htmlDestinations, err := rawHTMLDestinations(htmlContents)
			if err != nil {
				return ast.WalkStop, err
			}
			destinations = append(destinations, htmlDestinations...)
		}
		return ast.WalkContinue, nil
	}); err != nil {
		return []string{path + ": " + err.Error()}
	}

	var issues []string
	report := func(issue string) { issues = append(issues, path+": "+issue) }
	for _, destination := range destinations {
		parsed, err := url.Parse(destination.value)
		if err != nil {
			report("invalid destination " + destination.value + ": " + err.Error())
			continue
		}
		external := parsed.IsAbs() || parsed.Host != ""
		if destination.isImage && external && isMasterPinnedRepositoryURL(parsed) {
			report("repository image must not be pinned to master: " + destination.value)
		}
		if external || destination.value == "" || strings.HasPrefix(destination.value, "#") {
			continue
		}
		if strings.HasPrefix(parsed.Path, "/") {
			report("repository destination must be relative to its source file: " + destination.value)
			continue
		}
		if ext != ".md" || parsed.Path == "" {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, filepath.Dir(path), parsed.Path)); err != nil {
			report("repository destination does not exist: " + destination.value)
		}
	}
	return issues
}

func rawHTMLDestinations(contents []byte) ([]markdownDestination, error) {
	var destinations []markdownDestination
	tokenizer := html.NewTokenizer(strings.NewReader(string(contents)))
	for {
		switch tokenizer.Next() {
		case html.ErrorToken:
			if errors.Is(tokenizer.Err(), io.EOF) {
				return destinations, nil
			}
			return nil, fmt.Errorf("cannot parse raw HTML: %w", tokenizer.Err())
		case html.StartTagToken, html.SelfClosingTagToken:
			token := tokenizer.Token()
			for _, attribute := range token.Attr {
				switch strings.ToLower(attribute.Key) {
				case "href":
					destinations = append(destinations, markdownDestination{value: attribute.Val})
				case "src":
					destinations = append(destinations, markdownDestination{value: attribute.Val, isImage: true})
				}
			}
		}
	}
}

func isMasterPinnedRepositoryURL(destination *url.URL) bool {
	path := strings.ToLower(destination.EscapedPath())
	switch strings.ToLower(destination.Hostname()) {
	case "github.com":
		return strings.HasPrefix(path, "/thrasher-corp/gocryptotrader/") && strings.Contains(path, "/master/")
	case "raw.githubusercontent.com":
		return strings.HasPrefix(path, "/thrasher-corp/gocryptotrader/master/") ||
			strings.HasPrefix(path, "/thrasher-corp/gocryptotrader/refs/heads/master/")
	default:
		return false
	}
}
