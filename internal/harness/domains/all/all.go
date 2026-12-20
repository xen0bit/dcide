// Package all registers every domain of the harness; import it for its
// side effect.
package all

import (
	_ "github.com/xen0bit/dcide/internal/harness/domains/chess"      // chess
	_ "github.com/xen0bit/dcide/internal/harness/domains/duplicates" // duplicates
	_ "github.com/xen0bit/dcide/internal/harness/domains/flow"       // flow
	_ "github.com/xen0bit/dcide/internal/harness/domains/judge"      // rubric-judge
	_ "github.com/xen0bit/dcide/internal/harness/domains/wikirace"   // wikirace
)
