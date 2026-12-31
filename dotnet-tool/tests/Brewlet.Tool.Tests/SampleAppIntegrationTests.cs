using System.Diagnostics;
using System.Text.Json;

namespace Brewlet.Tool.Tests;

/// <summary>
/// Publishes the repository's .NET sample (integration-tests/fixtures/dotnet), builds it
/// with the real brewlet CLI named by BREWLET_EXECUTABLE, and checks the artifact with
/// <c>brewlet verify</c> and <c>brewlet inspect</c>. Skipped when the variable is unset.
/// </summary>
public sealed class SampleAppIntegrationTests : IDisposable
{
    private const string Image = "registry.example.com/apps/dotnet-demo:v1";
    private readonly string work = Directory.CreateTempSubdirectory("brewlet-sample-").FullName;

    [Fact]
    public void The_sample_builds_verifies_and_launches_its_entry_assembly()
    {
        var brewlet = Environment.GetEnvironmentVariable("BREWLET_EXECUTABLE");
        Assert.SkipWhen(string.IsNullOrEmpty(brewlet), "set BREWLET_EXECUTABLE to the brewlet CLI to run this test");
        var published = Publish();
        var store = Path.Combine(work, "oci");
        var result = Path.Combine(work, "result.json");

        var status = Program.Run(
            ["build", Image, "--publish-dir", published, "--platform", "linux/amd64", "--platform", "linux/arm64",
             "--store", store, "--result", result, "--executable", brewlet!],
            TextWriter.Null,
            TextWriter.Null);

        Assert.Equal(0, status);
        var digest = JsonElement.Parse(File.ReadAllText(result)).GetProperty("digest").GetString();
        foreach (var platform in new[] { "linux/amd64", "linux/arm64" })
        {
            Assert.Equal(0, Cli(brewlet!, "verify", $"{store}@{digest}", "--platform", platform).Status);
        }

        var inspected = JsonElement.Parse(Cli(brewlet!, "inspect", Image, "--store", store, "-o", "json").Output);
        var launch = inspected.GetProperty("platforms")[0].GetProperty("launch").GetProperty("process");
        Assert.Equal(["/app/App.dll"], launch.GetProperty("args").EnumerateArray().Select(arg => arg.GetString()));
        Assert.Equal(0, launch.GetProperty("command").GetArrayLength());
        Assert.Equal("/app", launch.GetProperty("workingDir").GetString());

        Directory.Delete(store, recursive: true);
        Assert.Equal(0, Program.Run(
            ["build", Image, "--publish-dir", published, "--platform", "linux/amd64", "--platform", "linux/arm64",
             "--store", store, "--result", result, "--executable", brewlet!],
            TextWriter.Null,
            TextWriter.Null));
        Assert.Equal(digest, JsonElement.Parse(File.ReadAllText(result)).GetProperty("digest").GetString());
    }

    private string Publish()
    {
        var fixture = RepositoryPath("integration-tests", "fixtures", "dotnet");
        var source = Path.Combine(work, "src");
        foreach (var file in Directory.EnumerateFiles(fixture, "*", SearchOption.AllDirectories)
                     .Where(path => !path.Contains($"{Path.DirectorySeparatorChar}obj{Path.DirectorySeparatorChar}", StringComparison.Ordinal)
                                    && !path.Contains($"{Path.DirectorySeparatorChar}bin{Path.DirectorySeparatorChar}", StringComparison.Ordinal)
                                    && Path.GetFileName(path) != "global.json"))
        {
            var target = Path.Combine(source, Path.GetRelativePath(fixture, file));
            Directory.CreateDirectory(Path.GetDirectoryName(target)!);
            File.Copy(file, target);
        }

        var published = Path.Combine(work, "published");
        var (status, output) = Cli(
            "dotnet", "publish", Path.Combine(source, "App", "App.csproj"), "--configuration", "Release",
            "--output", published, "--self-contained", "false", "--nologo");
        Assert.True(status == 0, output);
        return published;
    }

    private static string RepositoryPath(params string[] parts)
    {
        for (var directory = new DirectoryInfo(AppContext.BaseDirectory); directory is not null; directory = directory.Parent)
        {
            var candidate = Path.Combine([directory.FullName, .. parts]);
            if (Directory.Exists(candidate))
            {
                return candidate;
            }
        }

        throw new DirectoryNotFoundException(Path.Combine(parts));
    }

    private (int Status, string Output) Cli(string executable, params string[] arguments)
    {
        var start = new ProcessStartInfo(executable)
        {
            RedirectStandardOutput = true,
            RedirectStandardError = true,
            WorkingDirectory = work,
        };
        foreach (var argument in arguments)
        {
            start.ArgumentList.Add(argument);
        }

        using var process = Process.Start(start)!;
        var error = process.StandardError.ReadToEndAsync();
        var output = process.StandardOutput.ReadToEnd();
        process.WaitForExit();
        return (process.ExitCode, output + error.Result);
    }

    public void Dispose() => Directory.Delete(work, recursive: true);
}
