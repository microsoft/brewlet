namespace Brewlet.Tool.Tests;

/// <summary>A stand-in brewlet executable that records its argv, staged files and launch.json.</summary>
internal sealed class FakeBrewlet : IDisposable
{
    public FakeBrewlet(int exitCode = 0)
    {
        Root = Directory.CreateTempSubdirectory("brewlet-fake-").FullName;
        Executable = Path.Combine(Root, "brewlet");
        File.WriteAllText(Executable, $$"""
            #!/bin/sh
            log='{{Root}}/run'
            printf '%s\n' "$@" > "$log.args"
            previous=''
            for argument in "$@"; do
              case "$argument" in
                *:/app) (cd "${argument%:/app}" && find . -type f | sort) >> "$log.files" ;;
              esac
              if [ "$previous" = --launch ]; then cp "$argument" "$log.launch"; fi
              previous="$argument"
            done
            exit {{exitCode}}

            """.ReplaceLineEndings("\n"));
        File.SetUnixFileMode(Executable, UnixFileMode.UserRead | UnixFileMode.UserWrite | UnixFileMode.UserExecute);
    }

    public string Root { get; }

    public string Executable { get; }

    public string[] Arguments => File.ReadAllLines(Path.Combine(Root, "run.args"));

    public string[] StagedFiles => File.ReadAllLines(Path.Combine(Root, "run.files"));

    public string Launch => File.ReadAllText(Path.Combine(Root, "run.launch"));

    public bool Ran => File.Exists(Path.Combine(Root, "run.args"));

    public void Dispose() => Directory.Delete(Root, recursive: true);
}
