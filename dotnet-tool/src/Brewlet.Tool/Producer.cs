namespace Brewlet.Tool;

/// <summary>Build and push: stage, describe, then hand every OCI step to the brewlet CLI.</summary>
internal static class Producer
{
    public static int Build(BuildRequest request, string executable, bool verbose, TextWriter log)
    {
        RequireImage(request.Image);
        foreach (var platform in request.Platforms)
        {
            BrewletCli.ValidatePlatform(platform);
        }

        var application = PublishOutput.Read(request.PublishDirectory, request.Entry);
        var launch = request.Launch is null ? null : LaunchDescriptor.Existing(request.Launch);
        RequireOutside(application.Directory, ".brewlet", "Run dotnet brewlet from outside the publish directory");
        RequireOutside(application.Directory, request.Store ?? BrewletCli.DefaultLayout(request.Image), "Choose a --store");
        if (request.Result is not null)
        {
            RequireOutside(application.Directory, request.Result, "Choose a --result");
        }

        var work = Directory.CreateDirectory(
            Path.Combine(".brewlet", "dotnet", "producer-" + Guid.NewGuid().ToString("N"))).FullName;
        try
        {
            var layers = Relative(LayerStaging.Stage(application, work));
            launch ??= LaunchDescriptor.Write(application.EntryAssembly, request.Process, work);
            var arguments = BrewletCli.BuildArguments(
                request.Image, request.Store, request.Platforms, launch, layers, request.Result);
            return BrewletCli.Run(executable, arguments, verbose, log);
        }
        finally
        {
            Directory.Delete(work, recursive: true);
        }
    }

    public static int Push(string image, string? store, string? pushResult, bool insecure, string executable, bool verbose, TextWriter log)
    {
        RequireImage(image);
        var layout = store ?? BrewletCli.DefaultLayout(image);
        if (!File.Exists(Path.Combine(layout, "index.json")))
        {
            throw new ProducerException($"No Brewlet build in {layout}; run 'dotnet brewlet build {image}' first");
        }

        return BrewletCli.Run(executable, BrewletCli.PushArguments(image, store, pushResult, insecure), verbose, log);
    }

    /// <summary>
    /// The staged layers relative to the working directory: the CLI reads a colon in a layer
    /// path as a platform separator, and an absolute path such as /work/team:api has one.
    /// </summary>
    private static StagedLayers Relative(StagedLayers layers) => layers with
    {
        Application = Path.GetRelativePath(Environment.CurrentDirectory, layers.Application),
        Dependencies = layers.Dependencies is null
            ? null
            : Path.GetRelativePath(Environment.CurrentDirectory, layers.Dependencies),
    };

    /// <summary>
    /// Refuses an output inside the publish directory: it would be packaged, and the
    /// staging directory's random name would change the layer digests on every build.
    /// Both paths are compared with their symbolic links resolved, so a publish
    /// directory that is a link to the working directory is still caught.
    /// </summary>
    private static void RequireOutside(string publishDirectory, string path, string fix)
    {
        var full = Path.GetFullPath(path);
        var relative = Path.GetRelativePath(Physical(publishDirectory), Physical(full));
        var outside = relative == ".."
            || relative.StartsWith(".." + Path.DirectorySeparatorChar, StringComparison.Ordinal)
            || Path.IsPathRooted(relative);
        if (!outside)
        {
            throw new ProducerException($"{full} is inside the publish directory {publishDirectory}. {fix} outside it.");
        }
    }

    /// <summary>
    /// The path with every symbolic link in it resolved. The part that doesn't exist yet,
    /// such as an output about to be created, is kept as written below its nearest
    /// existing ancestor.
    /// </summary>
    private static string Physical(string path)
    {
        var full = Path.GetFullPath(path);
        var root = Path.GetPathRoot(full)!;
        var resolved = root;
        var parts = full[root.Length..].Split(Path.DirectorySeparatorChar, StringSplitOptions.RemoveEmptyEntries);
        for (var index = 0; index < parts.Length; index++)
        {
            var next = Path.Combine(resolved, parts[index]);
            FileSystemInfo entry = Directory.Exists(next) ? new DirectoryInfo(next) : new FileInfo(next);
            if (!entry.Exists)
            {
                return Path.Combine([resolved, .. parts[index..]]);
            }

            resolved = entry.LinkTarget is null
                ? next
                : Path.GetFullPath(entry.ResolveLinkTarget(returnFinalTarget: true)!.FullName);
        }

        return resolved;
    }

    private static void RequireImage(string image)
    {
        if (string.IsNullOrWhiteSpace(image))
        {
            throw new ProducerException("An image reference is required");
        }
    }
}
