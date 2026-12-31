using System.Text.Json;

namespace Brewlet.Tool;

/// <summary>
/// Reads <c>dotnet publish</c> output. The entry assembly is the one named by the
/// <c>*.runtimeconfig.json</c>; a self-contained or Native AOT publish is refused,
/// because only a framework-dependent application runs on a platform-supplied runtime.
/// </summary>
internal static class PublishOutput
{
    private const string RuntimeConfigSuffix = ".runtimeconfig.json";

    public static PublishedApplication Read(string directory, string? entry)
    {
        var root = Path.GetFullPath(directory);
        if (!Directory.Exists(root))
        {
            throw new ProducerException($"Publish directory not found: {root}");
        }

        var name = EntryName(root, entry);
        var assembly = name + ".dll";
        if (!File.Exists(Path.Combine(root, assembly)))
        {
            throw new ProducerException($"{name}{RuntimeConfigSuffix} has no {assembly} beside it in {root}");
        }

        RequireFrameworkDependent(Path.Combine(root, name + RuntimeConfigSuffix), name);
        var deps = Path.Combine(root, name + ".deps.json");
        var packageFiles = File.Exists(deps)
            ? PackageFiles(deps, root)
            : new HashSet<string>(StringComparer.Ordinal);
        return new PublishedApplication(root, assembly, packageFiles);
    }

    private static string EntryName(string root, string? entry)
    {
        if (!string.IsNullOrWhiteSpace(entry))
        {
            var name = entry.EndsWith(".dll", StringComparison.OrdinalIgnoreCase) ? entry[..^4] : entry;
            if (name.Contains('/') || name.Contains('\\'))
            {
                throw new ProducerException($"--entry takes an assembly name, not a path: {entry}");
            }

            if (!File.Exists(Path.Combine(root, name + RuntimeConfigSuffix)))
            {
                throw new ProducerException($"No {name}{RuntimeConfigSuffix} in {root}");
            }

            return name;
        }

        var configs = Directory.GetFiles(root, "*" + RuntimeConfigSuffix, SearchOption.TopDirectoryOnly)
            .Select(path => Path.GetFileName(path)[..^RuntimeConfigSuffix.Length])
            .Order(StringComparer.Ordinal)
            .ToArray();
        return configs.Length switch
        {
            1 => configs[0],
            0 => throw new ProducerException(
                $"No *{RuntimeConfigSuffix} in {root}. Native AOT and single-file output have none: "
                + "package a Native AOT executable as a native workload with the brewlet CLI, or publish "
                + "framework-dependent with 'dotnet publish --self-contained false'."),
            _ => throw new ProducerException(
                $"Several applications in {root} ({string.Join(", ", configs)}); choose one with --entry"),
        };
    }

    private static void RequireFrameworkDependent(string runtimeConfig, string name)
    {
        JsonElement options;
        try
        {
            using var document = JsonDocument.Parse(File.ReadAllBytes(runtimeConfig), JsonOptions);
            if (document.RootElement.ValueKind != JsonValueKind.Object
                || !document.RootElement.TryGetProperty("runtimeOptions", out options)
                || options.ValueKind != JsonValueKind.Object)
            {
                throw new ProducerException($"{Path.GetFileName(runtimeConfig)} has no runtimeOptions object");
            }

            options = options.Clone();
        }
        catch (JsonException invalid)
        {
            throw new ProducerException($"{Path.GetFileName(runtimeConfig)} is not valid JSON: {invalid.Message}");
        }

        if (options.TryGetProperty("includedFrameworks", out _))
        {
            throw new ProducerException(
                $"{name} is published self-contained: it carries its own .NET runtime, so a platform-supplied "
                + "runtime image cannot run it. Publish with 'dotnet publish --self-contained false'.");
        }

        if (!options.TryGetProperty("framework", out _) && !options.TryGetProperty("frameworks", out _))
        {
            throw new ProducerException($"{Path.GetFileName(runtimeConfig)} names no shared framework");
        }
    }

    /// <summary>
    /// Publish-relative paths of the runtime, native and resource assets that NuGet
    /// packages contributed, as <c>dotnet publish</c> lays them out. Paths that are not
    /// in the publish directory are dropped, so a file is only ever moved, never invented.
    /// </summary>
    internal static HashSet<string> PackageFiles(string depsJson, string root)
    {
        using var document = ParseDeps(depsJson);
        try
        {
            return PackageFiles(document.RootElement, root);
        }
        catch (InvalidOperationException unexpected)
        {
            throw new ProducerException($"{Path.GetFileName(depsJson)} is not a deps file: {unexpected.Message}");
        }
    }

    private static HashSet<string> PackageFiles(JsonElement top, string root)
    {
        var files = new HashSet<string>(StringComparer.Ordinal);
        if (top.ValueKind != JsonValueKind.Object)
        {
            throw new InvalidOperationException("the root is not an object");
        }

        if (!top.TryGetProperty("libraries", out var libraries) || !top.TryGetProperty("targets", out var targets))
        {
            return files;
        }

        var packages = libraries.EnumerateObject()
            .Where(library => library.Value.TryGetProperty("type", out var type) && type.GetString() == "package")
            .Select(library => library.Name)
            .ToHashSet(StringComparer.Ordinal);
        foreach (var target in targets.EnumerateObject())
        {
            foreach (var library in target.Value.EnumerateObject().Where(library => packages.Contains(library.Name)))
            {
                foreach (var path in AssetPaths(library.Value))
                {
                    if (File.Exists(Path.Combine(root, path.Replace('/', Path.DirectorySeparatorChar))))
                    {
                        files.Add(path);
                    }
                }
            }
        }

        return files;
    }

    private static IEnumerable<string> AssetPaths(JsonElement library)
    {
        foreach (var group in new[] { "runtime", "native" })
        {
            if (library.TryGetProperty(group, out var assets))
            {
                foreach (var asset in assets.EnumerateObject())
                {
                    yield return FileName(asset.Name);
                }
            }
        }

        if (library.TryGetProperty("resources", out var resources))
        {
            foreach (var asset in resources.EnumerateObject())
            {
                if (asset.Value.TryGetProperty("locale", out var locale) && locale.GetString() is { Length: > 0 } culture)
                {
                    yield return culture + "/" + FileName(asset.Name);
                }
            }
        }

        if (library.TryGetProperty("runtimeTargets", out var runtimeTargets))
        {
            foreach (var asset in runtimeTargets.EnumerateObject())
            {
                yield return asset.Name;
            }
        }
    }

    private static string FileName(string path) => path[(path.LastIndexOf('/') + 1)..];

    private static JsonDocument ParseDeps(string depsJson)
    {
        try
        {
            return JsonDocument.Parse(File.ReadAllBytes(depsJson), JsonOptions);
        }
        catch (JsonException invalid)
        {
            throw new ProducerException($"{Path.GetFileName(depsJson)} is not valid JSON: {invalid.Message}");
        }
    }

    private static readonly JsonDocumentOptions JsonOptions = new()
    {
        AllowTrailingCommas = true,
        CommentHandling = JsonCommentHandling.Skip,
    };
}
