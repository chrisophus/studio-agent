.PHONY: dev
# Build the agent from this checkout and run the terminal client on them:
#   make dev ARGS="-resume <session>"
dev:
	./scripts/dev.sh $(ARGS)
