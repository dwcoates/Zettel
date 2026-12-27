package prompts

import "zettel/shared/layout"

// Dir answers where the corpus stands NOW. It is asked at every use, since a
// landing moves the corpus under a running daemon.
type Dir func() (string, error)

// Fixed is the corpus at dir wherever the checkout's layout names it: a
// directory an operator or a test names outright.
func Fixed(dir string) Dir {
	return func() (string, error) { return dir, nil }
}

// InCheckout is the corpus where the layout of the checkout at root names it.
func InCheckout(root string) Dir {
	return func() (string, error) { return layout.SourcePath(root, layout.Prompts) }
}

// Load reads one brief by name from where the corpus stands now.
func (d Dir) Load(name string) (Prompt, error) {
	dir, err := d()
	if err != nil {
		return Prompt{}, err
	}
	return Load(dir, name)
}

// Splicer is the package's Splicer over where the corpus stands at each use.
func (d Dir) Splicer() func(name string, values map[string]string) (string, error) {
	return func(name string, values map[string]string) (string, error) {
		brief, err := d.Load(name)
		if err != nil {
			return "", err
		}
		return brief.Splice(values)
	}
}
