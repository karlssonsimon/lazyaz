COMPOSE ?= podman compose
AZURITE_ENDPOINT := http://127.0.0.1:10100/devstoreaccount1

.PHONY: test integration

test:
	go test -race ./...

# Starts the emulators in compose.yaml, runs the tests that need them and
# stops the emulators again whether the tests pass or not.
integration:
	$(COMPOSE) up -d
	@status=0; \
	for attempt in $$(seq 1 50); do \
		nc -z 127.0.0.1 10100 2>/dev/null && break; \
		sleep 0.2; \
	done; \
	LAZYAZ_AZURITE_ENDPOINT=$(AZURITE_ENDPOINT) go test -race -count=1 -v -run Azurite ./internal/azure/blob/ || status=$$?; \
	$(COMPOSE) down; \
	exit $$status
