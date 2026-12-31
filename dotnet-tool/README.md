# Optional .NET producer

`Brewlet.Tool` is a local .NET tool, run as `dotnet brewlet`, that packages
the output of `dotnet publish` as a Brewlet application image. It holds the
.NET knowledge only: it reads the publish directory, stages its files as `/app`
layers, writes the launch descriptor and then runs the language-neutral
`brewlet` executable through an argv list, not a shell. The matching Brewlet
CLI must be installed explicitly.

Framework-dependent output is supported. Self-contained output carries its own
runtime and is refused; Native AOT output is a native workload (see
[Native](../docs/native.md)) and is refused too.

```sh
dotnet publish App/App.csproj --configuration Release --output published --self-contained false
dotnet brewlet build registry.example.com/apps/api:v1 --publish-dir published \
  --platform linux/amd64 --platform linux/arm64
dotnet brewlet push registry.example.com/apps/api:v1
```

`build` never contacts a registry and `push` uploads the layout `build` wrote,
unchanged. See the [.NET tool reference](../docs/dotnet-tool.md) for every
option, installation and CI examples.

## Develop

```sh
make test-dotnet-tool   # builds bin/brewlet, then runs the tests against it
make dotnet-tool        # packs dist/dotnet-tool/Brewlet.Tool.<version>.nupkg
```

The tool version is read from `release.json`, so a package always names its
matching CLI release. The sample test publishes
`integration-tests/fixtures/dotnet`, builds it with the CLI named by
`BREWLET_EXECUTABLE`, then checks it with `brewlet verify` and
`brewlet inspect`; without that variable it is skipped.
