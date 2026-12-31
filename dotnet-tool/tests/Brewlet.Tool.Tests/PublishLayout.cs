using System.Text.Json;

namespace Brewlet.Tool.Tests;

/// <summary>Writes <c>dotnet publish</c>-shaped directories into a temporary folder.</summary>
internal sealed class PublishLayout : IDisposable
{
    public PublishLayout()
    {
        Root = System.IO.Directory.CreateTempSubdirectory("brewlet-dotnet-").FullName;
        Directory = System.IO.Directory.CreateDirectory(Path.Combine(Root, "published")).FullName;
    }

    public string Root { get; }

    public string Directory { get; }

    public PublishLayout File(string relative, string content = "x")
    {
        var path = Path.Combine(Directory, relative);
        System.IO.Directory.CreateDirectory(Path.GetDirectoryName(path)!);
        System.IO.File.WriteAllText(path, content);
        return this;
    }

    public PublishLayout RuntimeConfig(string name, params string[] frameworks) =>
        File($"{name}.runtimeconfig.json", JsonSerializer.Serialize(new
        {
            runtimeOptions = new
            {
                tfm = "net10.0",
                frameworks = frameworks.Select(framework => new { name = framework, version = "10.0.0" }),
            },
        }));

    public PublishLayout SelfContainedRuntimeConfig(string name) =>
        File($"{name}.runtimeconfig.json", """
            {"runtimeOptions": {"tfm": "net10.0", "includedFrameworks": [{"name": "Microsoft.NETCore.App", "version": "10.0.0"}]}}
            """);

    /// <summary>A console app with one project reference and one NuGet package with every asset kind.</summary>
    public PublishLayout ConsoleApp(string name = "App")
    {
        RuntimeConfig(name, "Microsoft.NETCore.App");
        File($"{name}.dll").File("Greeting.dll").File("Newtonsoft.Json.dll")
            .File("de/Newtonsoft.Json.resources.dll").File("runtimes/linux-x64/native/libsample.so")
            .File("appsettings.json", "{}");
        return File($"{name}.deps.json", """
            {
              "runtimeTarget": {"name": ".NETCoreApp,Version=v10.0"},
              "targets": {
                ".NETCoreApp,Version=v10.0": {
                  "__NAME__/1.0.0": {"dependencies": {"Greeting": "1.0.0", "Newtonsoft.Json": "13.0.4"}, "runtime": {"__NAME__.dll": {}}},
                  "Greeting/1.0.0": {"runtime": {"Greeting.dll": {}}},
                  "Newtonsoft.Json/13.0.4": {
                    "runtime": {"lib/net6.0/Newtonsoft.Json.dll": {"assemblyVersion": "13.0.0.0"}},
                    "resources": {"lib/net6.0/de/Newtonsoft.Json.resources.dll": {"locale": "de"}},
                    "runtimeTargets": {
                      "runtimes/linux-x64/native/libsample.so": {"rid": "linux-x64", "assetType": "native"},
                      "runtimes/win-x64/native/sample.dll": {"rid": "win-x64", "assetType": "native"}
                    }
                  }
                }
              },
              "libraries": {
                "__NAME__/1.0.0": {"type": "project", "serviceable": false, "sha512": ""},
                "Greeting/1.0.0": {"type": "project", "serviceable": false, "sha512": ""},
                "Newtonsoft.Json/13.0.4": {"type": "package", "serviceable": true, "sha512": "sha512-x", "path": "newtonsoft.json/13.0.4"}
              }
            }
            """.Replace("__NAME__", name, StringComparison.Ordinal));
    }

    public void Dispose() => System.IO.Directory.Delete(Root, recursive: true);
}
