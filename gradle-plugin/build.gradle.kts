plugins {
    `java-gradle-plugin`
    `maven-publish`
}

group = "sh.brewlet"
version = "0.14.6"

repositories { mavenCentral() }

dependencies {
    testImplementation("org.junit.jupiter:junit-jupiter:6.1.3")
    testRuntimeOnly("org.junit.platform:junit-platform-launcher")
}

java {
    withSourcesJar()
    withJavadocJar()
}

tasks.withType<JavaCompile>().configureEach { options.release = 17 }

// Every published JAR carries its license and notices, and equal sources give equal bytes.
tasks.withType<Jar>().configureEach { metaInf { from("../LICENSE.txt", "NOTICE.txt") } }

tasks.javadoc {
    (options as StandardJavadocDocletOptions).apply {
        noTimestamp(true)
        addBooleanOption("Xdoclint:none", true)
    }
}

tasks.test {
    useJUnitPlatform()
    // ConformanceTest reads the shared suite from outside this project.
    inputs.file("../conformance/artifact-v1.json").withPathSensitivity(PathSensitivity.NONE)
}

gradlePlugin {
    plugins {
        create("brewlet") {
            id = "sh.brewlet"
            implementationClass = "sh.brewlet.gradle.BrewletPlugin"
            displayName = "Brewlet Gradle producer"
            description = "Optional Java producer for language-neutral Brewlet application images."
        }
    }
}

// The plugin itself and the marker that resolves plugins { id("sh.brewlet") version "..." }.
publishing.publications.withType<MavenPublication>().configureEach {
    pom {
        name = "Brewlet Gradle producer"
        description = "Optional Java producer for language-neutral Brewlet application images."
        url = "https://github.com/microsoft/brewlet"
        licenses {
            license {
                name = "MIT License"
                url = "https://opensource.org/license/mit"
            }
        }
        scm {
            connection = "scm:git:https://github.com/microsoft/brewlet.git"
            developerConnection = "scm:git:https://github.com/microsoft/brewlet.git"
            url = "https://github.com/microsoft/brewlet"
        }
        developers {
            developer {
                id = "microsoft"
                name = "Brewlet contributors"
                organization = "Microsoft"
            }
        }
    }
}
