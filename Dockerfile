FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/staterift ./cmd/staterift \
 && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w" -o /out/fakes ./demo/fakes

FROM --platform=$BUILDPLATFORM alpine:3.25 AS tools
ARG TARGETARCH
ARG TOFU_VERSION=1.13.13
ARG TERRAGRUNT_VERSION=1.2.4
RUN apk add --no-cache curl unzip
WORKDIR /tmp/tools
RUN curl -fsSLO "https://github.com/opentofu/opentofu/releases/download/v${TOFU_VERSION}/tofu_${TOFU_VERSION}_linux_${TARGETARCH}.zip" \
 && curl -fsSLO "https://github.com/opentofu/opentofu/releases/download/v${TOFU_VERSION}/tofu_${TOFU_VERSION}_SHA256SUMS" \
 && grep " tofu_${TOFU_VERSION}_linux_${TARGETARCH}.zip$" "tofu_${TOFU_VERSION}_SHA256SUMS" | sha256sum -c - \
 && unzip -q "tofu_${TOFU_VERSION}_linux_${TARGETARCH}.zip" tofu \
 && curl -fsSLO "https://github.com/gruntwork-io/terragrunt/releases/download/v${TERRAGRUNT_VERSION}/terragrunt_linux_${TARGETARCH}" \
 && curl -fsSL -o tg_SHA256SUMS "https://github.com/gruntwork-io/terragrunt/releases/download/v${TERRAGRUNT_VERSION}/SHA256SUMS" \
 && grep " terragrunt_linux_${TARGETARCH}$" tg_SHA256SUMS | sha256sum -c - \
 && install -m 0755 tofu /usr/local/bin/tofu \
 && install -m 0755 "terragrunt_linux_${TARGETARCH}" /usr/local/bin/terragrunt

FROM alpine:3.25 AS fakes
COPY --from=build /out/fakes /usr/local/bin/fakes
USER 65532:65532
ENTRYPOINT ["fakes"]

FROM alpine:3.25
RUN apk add --no-cache ca-certificates git openssh-client \
 && adduser -D -H -u 65532 -h /tmp staterift \
 && mkdir -p /data/plugin-cache /etc/staterift && chown -R 65532:65532 /data
COPY --from=tools /usr/local/bin/tofu /usr/local/bin/terragrunt /usr/local/bin/
COPY --from=build /out/staterift /usr/local/bin/staterift
ENV HOME=/tmp \
    STATERIFT_CONFIG=/etc/staterift/staterift.yaml
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["staterift"]
CMD ["serve"]
