FROM alpine:3.22@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f
RUN wget -q -T 20 -O /dev/null https://github.com
RUN --mount=type=secret,id=BLOCKED,env=BLOCKED \
    for target in $BLOCKED; do \
      if nc -z -w 5 "${target%:*}" "${target##*:}"; then echo "REACHED $target"; exit 1; fi; \
      echo "blocked $target"; \
    done
