namespace Brewlet.Tool;

/// <summary>
/// Copies a publish directory into two layer directories without changing any file's
/// bytes or name: package assets in one, everything else in the other. Symbolic links
/// are refused, files become world-readable (0644, or 0755 when executable) and
/// directories searchable (0755), and directory times are fixed so a rebuild of the
/// same output produces the same layers.
/// </summary>
internal static class LayerStaging
{
    private const UnixFileMode Mode0755 =
        UnixFileMode.UserRead | UnixFileMode.UserWrite | UnixFileMode.UserExecute
        | UnixFileMode.GroupRead | UnixFileMode.GroupExecute
        | UnixFileMode.OtherRead | UnixFileMode.OtherExecute;

    private const UnixFileMode AnyExecute =
        UnixFileMode.UserExecute | UnixFileMode.GroupExecute | UnixFileMode.OtherExecute;

    private const UnixFileMode File0644 =
        UnixFileMode.UserRead | UnixFileMode.UserWrite | UnixFileMode.GroupRead | UnixFileMode.OtherRead;

    public static StagedLayers Stage(PublishedApplication application, string output)
    {
        var app = CreateDirectory(Path.Combine(output, "application"));
        string? dependencies = application.PackageFiles.Count == 0
            ? null
            : CreateDirectory(Path.Combine(output, "dependencies"));
        var created = new List<string> { app };
        if (dependencies is not null)
        {
            created.Add(dependencies);
        }

        foreach (var entry in Entries(application.Directory))
        {
            if (entry is DirectoryInfo)
            {
                continue;
            }

            var relative = Path.GetRelativePath(application.Directory, entry.FullName).Replace('\\', '/');
            var layer = dependencies is not null && application.PackageFiles.Contains(relative) ? dependencies : app;
            var target = Path.Combine(layer, relative.Replace('/', Path.DirectorySeparatorChar));
            var parent = Path.GetDirectoryName(target)!;
            if (!Directory.Exists(parent))
            {
                CreateDirectories(layer, parent, created);
            }

            File.Copy(entry.FullName, target);
            File.SetLastWriteTimeUtc(target, entry.LastWriteTimeUtc);
            if (!OperatingSystem.IsWindows())
            {
                var executable = (File.GetUnixFileMode(entry.FullName) & AnyExecute) != 0;
                File.SetUnixFileMode(target, executable ? Mode0755 : File0644);
            }
        }

        foreach (var directory in Entries(application.Directory).OfType<DirectoryInfo>())
        {
            var relative = Path.GetRelativePath(application.Directory, directory.FullName);
            var target = Path.Combine(app, relative);
            if (!Directory.Exists(target) && !Directory.Exists(Path.Combine(dependencies ?? app, relative)))
            {
                CreateDirectories(app, target, created);
            }
        }

        foreach (var directory in created.OrderByDescending(path => path.Length))
        {
            Directory.SetLastWriteTimeUtc(directory, DateTime.UnixEpoch);
        }

        return new StagedLayers(app, dependencies);
    }

    // Walks one directory at a time and refuses a link before descending, so a link to a
    // directory the user cannot read, or back to the publish directory, is never followed.
    private static IEnumerable<FileSystemInfo> Entries(string root)
    {
        var entries = new List<FileSystemInfo>();
        var pending = new Stack<DirectoryInfo>();
        pending.Push(new DirectoryInfo(root));
        while (pending.Count > 0)
        {
            var options = new EnumerationOptions { AttributesToSkip = 0, IgnoreInaccessible = false };
            foreach (var entry in pending.Pop().EnumerateFileSystemInfos("*", options))
            {
                if (entry.LinkTarget is not null)
                {
                    var relative = Path.GetRelativePath(root, entry.FullName).Replace('\\', '/');
                    throw new ProducerException($"Symbolic links are not producer inputs: {relative}");
                }

                entries.Add(entry);
                if (entry is DirectoryInfo directory)
                {
                    pending.Push(directory);
                }
            }
        }

        return entries.OrderBy(entry => entry.FullName, StringComparer.Ordinal);
    }

    private static void CreateDirectories(string layer, string directory, List<string> created)
    {
        var missing = new Stack<string>();
        for (var current = directory; current.Length > layer.Length && !Directory.Exists(current);
             current = Path.GetDirectoryName(current)!)
        {
            missing.Push(current);
        }

        while (missing.Count > 0)
        {
            created.Add(CreateDirectory(missing.Pop()));
        }
    }

    private static string CreateDirectory(string path)
    {
        var info = OperatingSystem.IsWindows()
            ? Directory.CreateDirectory(path)
            : Directory.CreateDirectory(path, Mode0755);
        if (!OperatingSystem.IsWindows())
        {
            File.SetUnixFileMode(info.FullName, Mode0755);
        }

        return info.FullName;
    }
}
