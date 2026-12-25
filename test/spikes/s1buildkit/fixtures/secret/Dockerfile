FROM alpine:3.22@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f
RUN --mount=type=secret,id=CANARY,env=CANARY test "$(printf %s "$CANARY" | sha256sum | cut -c1-64)" = adbd79245a03de3c8f40268b1f983e54ac4d9c7904d086db62408811a786ce65
