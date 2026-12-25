package prompts

// RenderCoreComposeIM returns the English single-source system prompt for IM CoreCompose.
func RenderCoreComposeIM() string { return render("outbound/core_compose_im", nil) }

// RenderCoreComposeDoc returns the English single-source system prompt for document CoreCompose.
func RenderCoreComposeDoc() string { return render("outbound/core_compose_doc", nil) }
