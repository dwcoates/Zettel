package main

import "fmt"

// connection is one part of the graph joined to it late, or read only at the
// exit: nothing the compiler checks says it was made.
type connection struct {
	name string
	made bool
}

// requireConnections refuses by name the first of CONNECTIONS never made, so a
// line forgotten in buildGraph refuses the boot instead of leaving out, in
// silence, what the part does.
func requireConnections(connections ...connection) error {
	for _, c := range connections {
		if !c.made {
			return fmt.Errorf("zettel: the graph was built without %s", c.name)
		}
	}
	return nil
}
